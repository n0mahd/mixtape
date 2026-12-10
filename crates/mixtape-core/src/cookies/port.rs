//! Cookie sync's store port (`CookieStore`), mirroring [`crate::artifacts::port::ArtifactStore`].
//!
//! `mixtape-web` implements [`CookieStore`] against the hub's on-disk `index.json` and
//! encrypted `mixtape-keystore` vault (`CookieHub`); callers on async runtimes invoke it
//! from `spawn_blocking`, so every method is synchronous.
//!
//! **Security invariant:** nothing in this module ever holds, accepts, or returns a cookie
//! value. Raw values stay quarantined in the hub's vault adapter and wire framing
//! (`mixtape-web::cookies::{seal, wire, store}`).

use std::collections::BTreeMap;
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::{Mutex, PoisonError};

use serde::{Deserialize, Serialize};
use thiserror::Error;

use super::{
    Browser, Consent, CookieError, CookieKey, CookieMeta, Mode, PROTOCOL, Policy, PolicyAnswer,
    Role, Rule, SinkStatus, SourceStatus, Status, Tombstone, Verdict, normalize_domain,
    rule_matches,
};

/// Tombstones are kept this long (30 days, in seconds).
pub const STONE_AGE: i64 = 30 * 86_400;
/// Tombstones are capped at this many newest entries; older ones advance `floor`.
pub const STONE_COUNT: usize = 1000;

/// Why a cookie store operation was refused or failed. Never carries a cookie value.
#[derive(Clone, Debug, PartialEq, Eq, Error)]
pub enum StoreError {
    /// The request was wrong or refused by policy; the sentence says how.
    #[error("{0}")]
    Bad(String),
    /// The store itself failed (vault, index persistence, or internal error).
    #[error("{0}")]
    Failed(String),
}

impl StoreError {
    #[must_use]
    pub fn message(&self) -> &str {
        match self {
            Self::Bad(m) | Self::Failed(m) => m,
        }
    }
}

impl From<CookieError> for StoreError {
    fn from(e: CookieError) -> Self {
        Self::Bad(e.to_string())
    }
}

/// One cookie within a domain, identified by its name and path (never its value).
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
pub struct CookieTarget {
    pub name: String,
    pub path: String,
}

impl CookieTarget {
    #[must_use]
    pub fn new(name: impl Into<String>, path: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            path: path.into(),
        }
    }
}

/// What the owner set for one paired client, and what it last said.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct MachineState {
    #[serde(default)]
    pub role: Role,
    /// The browser it reads as a source; `None` lets mxtp pick.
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

/// One domain in the store (metadata only, never cookie values).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct DomainEntry {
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
pub struct Seen {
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
pub struct Stone {
    pub generation: u64,
    pub at: i64,
    pub what: Tombstone,
}

/// The cookie store's metadata index (`index.json`). Never holds a cookie value.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct CookieIndex {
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

/// Normalizes a domain or pasted website URL (`https://github.com/settings` → `github.com`).
///
/// # Errors
/// [`CookieError::IpLiteral`] for an address or `localhost`, else [`CookieError::BadDomain`].
pub fn normalize_site_input(raw: &str) -> Result<String, CookieError> {
    let mut s = raw.trim();
    if let Some(rest) = s
        .strip_prefix("https://")
        .or_else(|| s.strip_prefix("http://"))
        .or_else(|| s.strip_prefix("HTTPS://"))
        .or_else(|| s.strip_prefix("HTTP://"))
    {
        s = rest;
    }
    if let Some(i) = s.find(['/', '?', '#']) {
        s = &s[..i];
    }
    if let Some((host, port)) = s.rsplit_once(':')
        && !port.is_empty()
        && port.bytes().all(|b| b.is_ascii_digit())
    {
        s = host;
    }
    normalize_domain(s)
}

/// Strips a leading `www.` when there is a parent domain behind it (`www.example.com` →
/// `example.com`) so pasted URLs match cookies on both `.example.com` and `www.example.com`.
#[must_use]
pub fn strip_www(domain: String) -> String {
    if let Some(rest) = domain.strip_prefix("www.")
        && rest.contains('.')
    {
        return rest.to_owned();
    }
    domain
}

impl CookieIndex {
    /// Builds what `GET /api/cookies/policy` answers `client`.
    #[must_use]
    pub fn policy_answer(
        &self,
        client: &str,
        enabled: bool,
        hard_block_hosts: &[String],
        hard_block_names: &[String],
    ) -> PolicyAnswer {
        let m = self.machines.get(client).cloned().unwrap_or_default();
        PolicyAnswer {
            protocol: PROTOCOL,
            enabled,
            role: if enabled { m.role } else { Role::Off },
            browser: m.browser,
            policy: self.policy.clone(),
            hard_block_hosts: hard_block_hosts.to_vec(),
            hard_block_names: hard_block_names.to_vec(),
        }
    }

    /// Advances `generation` by one and returns the new value.
    pub fn bump_generation(&mut self) -> u64 {
        self.generation += 1;
        self.generation
    }

    /// Advances `policy.version` by one.
    pub fn bump_policy(&mut self) {
        self.policy.version += 1;
    }

    /// Records a tombstone at the current `generation`.
    pub fn push_tombstone(&mut self, at: i64, what: Tombstone) {
        let generation = self.generation;
        self.tombstones.push(Stone {
            generation,
            at,
            what,
        });
    }

    /// Lets go of tombstones older than [`STONE_AGE`] or beyond the newest [`STONE_COUNT`];
    /// a sink behind the newest one let go gets a full answer.
    pub fn prune_tombstones(&mut self, now: i64) {
        let cut = self.tombstones.len().saturating_sub(STONE_COUNT);
        let mut floor = self.floor;
        let mut kept = Vec::with_capacity(self.tombstones.len());
        for (i, s) in self.tombstones.drain(..).enumerate() {
            if i < cut || now - s.at > STONE_AGE {
                floor = floor.max(s.generation);
            } else {
                kept.push(s);
            }
        }
        self.tombstones = kept;
        self.floor = floor;
    }

    /// Replaces or inserts the policy rule for `pattern` and keeps rules sorted.
    pub fn set_rule(&mut self, pattern: &str, verdict: Verdict) {
        self.policy.rules.retain(|r| {
            normalize_domain(r.pattern.trim_start_matches("*.")).as_deref() != Ok(pattern)
        });
        self.policy.rules.push(Rule {
            pattern: pattern.to_owned(),
            verdict,
        });
        self.policy.rules.sort_by(|a, b| a.pattern.cmp(&b.pattern));
    }

    /// Marks every `seen` domain matched by `pattern` as reviewed.
    pub fn mark_reviewed(&mut self, pattern: &str) {
        for (d, s) in &mut self.seen {
            if rule_matches(pattern, d) {
                s.reviewed = true;
            }
        }
    }

    /// Drops any `seen` entry the current policy doesn't allow observing (hard-blocked hosts,
    /// and in Allowlist mode every domain that isn't kept). Returns `true` if anything changed.
    pub fn prune_seen_for_policy(&mut self, hard_block_hosts: &[&str]) -> bool {
        let before = self.seen.len();
        let policy = &self.policy;
        self.seen
            .retain(|d, _| policy.may_observe(d, hard_block_hosts));
        self.seen.len() != before
    }

    /// Pure index mutation for [`CookieStore::keep`]: never touches cookie values or the vault.
    ///
    /// # Errors
    /// [`StoreError::Bad`] for an invalid or hard-blocked domain.
    pub fn apply_keep(
        &mut self,
        domain: &str,
        cookie: Option<CookieTarget>,
        hard_block_hosts: &[&str],
    ) -> Result<(), StoreError> {
        let mut domain = normalize_site_input(domain)?;
        if cookie.is_none() {
            domain = strip_www(domain);
        }
        if hard_block_hosts.iter().any(|h| rule_matches(h, &domain)) {
            return Err(StoreError::Bad(
                "That is this hub's own address: its cookies never sync.".to_owned(),
            ));
        }
        if let Some(CookieTarget { name, path }) = cookie {
            self.policy
                .revoked
                .retain(|k| !(k.domain == domain && k.name == name && k.path == path));
            if self.policy.domain_status(&domain, hard_block_hosts) != Status::Kept {
                self.set_rule(&domain, Verdict::Keep);
            }
        } else {
            self.set_rule(&domain, Verdict::Keep);
        }
        self.mark_reviewed(&domain);
        self.bump_policy();
        self.bump_generation();
        Ok(())
    }

    /// Pure index mutation for [`CookieStore::on`]: advances generation and policy version
    /// and prunes any `seen` entries the current policy forbids.
    pub fn apply_on(&mut self, hard_block_hosts: &[&str]) {
        self.bump_generation();
        self.bump_policy();
        self.prune_seen_for_policy(hard_block_hosts);
    }
}

/// Cookie sync's metadata and policy store port.
///
/// `mixtape-web` implements this against the hub's on-disk `index.json` and encrypted
/// `mixtape-keystore` vault (`CookieHub`); pages, the CLI admin API, and `/api/cookies/policy`
/// share this port, while raw cookie values remain exclusively inside the hub's vault and
/// `/api/cookies/sync` framing.
pub trait CookieStore: Send + Sync + std::fmt::Debug {
    /// A snapshot of the metadata index. Never contains cookie values.
    ///
    /// # Errors
    /// The store can't be read.
    fn index(&self) -> Result<CookieIndex, StoreError>;

    /// The hub's own host (empty if unknown), always hard-blocked from syncing.
    fn hub_host(&self) -> &str;

    /// All hosts hard-blocked from syncing (the hub's own host).
    fn hard_block_hosts(&self) -> &[String];

    /// Builds the policy answer for `client` given whether cookie sync is `enabled`.
    ///
    /// # Errors
    /// The store can't be read.
    fn policy_answer(&self, client: &str, enabled: bool) -> Result<PolicyAnswer, StoreError>;

    /// Keeps a domain (a rule that syncs it and its subdomains) or, with `cookie`, lets one
    /// revoked cookie sync again (keeping its domain if it wasn't).
    ///
    /// # Errors
    /// An invalid or hard-blocked domain, or a store failure.
    fn keep(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError>;

    /// Revokes a domain (stopping it and its subdomains, purging any stored bundles) or one
    /// cookie within a domain.
    ///
    /// # Errors
    /// An invalid domain or a store failure.
    fn revoke(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError>;

    /// Removes an explicit rule (and per-cookie revocations) for a domain, purging any stored
    /// cookies that are no longer kept. Returns `true` when something changed.
    ///
    /// # Errors
    /// An invalid domain or a store failure.
    fn remove(&self, domain: &str) -> Result<bool, StoreError>;

    /// Revokes everything: empties the vault, turns every keeping rule into a revoking one,
    /// resets the policy to an allowlist, and emits [`Tombstone::All`]. Returns the count of
    /// stored domains purged.
    ///
    /// # Errors
    /// A store failure.
    fn revoke_all(&self) -> Result<usize, StoreError>;

    /// Sets a paired machine's role and source browser. A machine that stops being a source
    /// has the domains it sourced purged.
    ///
    /// # Errors
    /// A store failure.
    fn set_role(
        &self,
        client: &str,
        role: Role,
        browser: Option<Browser>,
    ) -> Result<(), StoreError>;

    /// Switches between [`Mode::Allowlist`] and [`Mode::Blocklist`]. Moving to an allowlist
    /// purges stored domains no longer kept and prunes non-allowlisted `seen` entries.
    ///
    /// # Errors
    /// A store failure.
    fn set_mode(&self, mode: Mode) -> Result<(), StoreError>;

    /// Turns cookie sync on: advances generation and policy version so machines polling `?v=`
    /// pick up the change, and prunes any `seen` entries the policy forbids.
    ///
    /// # Errors
    /// A store failure.
    fn on(&self) -> Result<(), StoreError>;

    /// Turns cookie sync off: empties the vault, sets every machine's role to [`Role::Off`],
    /// clears sink state, and emits [`Tombstone::All`]. Policy rules stay for when it turns
    /// back on.
    ///
    /// # Errors
    /// A store failure.
    fn off(&self) -> Result<(), StoreError>;
}

/// Pure, in-memory [`CookieStore`] fake (zero I/O, zero cookie values) for tests and
/// decoupled port contract verification.
#[derive(Debug)]
pub struct MemoryCookieStore {
    inner: Mutex<CookieIndex>,
    hard_block_hosts: Vec<String>,
    hard_block_names: Vec<String>,
    now: AtomicI64,
}

impl MemoryCookieStore {
    /// Creates an empty in-memory store with the given hard-blocked hosts and cookie names.
    #[must_use]
    pub fn new(hard_block_hosts: Vec<String>, hard_block_names: Vec<String>) -> Self {
        Self {
            inner: Mutex::new(CookieIndex::default()),
            hard_block_hosts,
            hard_block_names,
            now: AtomicI64::new(1_000_000),
        }
    }

    /// Creates an empty in-memory store for `hub_host`, hard-blocking `hub_host` and
    /// `__Host-mixtape`.
    #[must_use]
    pub fn with_hub_host(hub_host: impl Into<String>) -> Self {
        let host = hub_host.into();
        let hosts = if host.is_empty() {
            Vec::new()
        } else {
            vec![host]
        };
        Self::new(hosts, vec!["__Host-mixtape".to_owned()])
    }

    /// Sets the deterministic clock used for tombstone timestamps and metadata updates.
    pub fn set_now(&self, now: i64) {
        self.now.store(now, Ordering::Relaxed);
    }

    /// Seeds a metadata-only [`DomainEntry`] (no cookie values) for contract testing.
    pub fn seed_domain(&self, domain: impl Into<String>, entry: DomainEntry) {
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.domains.insert(domain.into(), entry);
    }

    /// Seeds a [`Seen`] inventory entry for contract testing.
    pub fn seed_seen(&self, domain: impl Into<String>, seen: Seen) {
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.seen.insert(domain.into(), seen);
    }

    fn hard_refs(&self) -> Vec<&str> {
        self.hard_block_hosts.iter().map(String::as_str).collect()
    }

    fn now(&self) -> i64 {
        self.now.load(Ordering::Relaxed)
    }

    fn purge_where(
        idx: &mut CookieIndex,
        now: i64,
        drop: impl Fn(&str, &DomainEntry) -> bool,
    ) -> usize {
        let gone: Vec<String> = idx
            .domains
            .iter()
            .filter(|(d, e)| drop(d, e))
            .map(|(d, _)| d.clone())
            .collect();
        for d in &gone {
            idx.domains.remove(d);
            idx.push_tombstone(now, Tombstone::Domain(d.clone()));
        }
        gone.len()
    }
}

impl CookieStore for MemoryCookieStore {
    fn index(&self) -> Result<CookieIndex, StoreError> {
        Ok(self
            .inner
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .clone())
    }

    fn hub_host(&self) -> &str {
        self.hard_block_hosts.first().map_or("", String::as_str)
    }

    fn hard_block_hosts(&self) -> &[String] {
        &self.hard_block_hosts
    }

    fn policy_answer(&self, client: &str, enabled: bool) -> Result<PolicyAnswer, StoreError> {
        let idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        Ok(idx.policy_answer(
            client,
            enabled,
            &self.hard_block_hosts,
            &self.hard_block_names,
        ))
    }

    fn keep(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError> {
        let hard = self.hard_refs();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.apply_keep(domain, cookie, &hard)
    }

    fn revoke(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError> {
        let raw = normalize_site_input(domain)?;
        let domain = if cookie.is_none() {
            strip_www(raw.clone())
        } else {
            raw.clone()
        };
        let hard = self.hard_refs();
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.bump_generation();
        idx.bump_policy();
        if let Some(CookieTarget { name, path }) = cookie {
            let key = CookieKey {
                domain: domain.clone(),
                name,
                path,
            };
            if !idx.policy.revoked.contains(&key) {
                idx.policy.revoked.push(key.clone());
                idx.policy.revoked.sort();
            }
            let generation = idx.generation;
            let remove_domain = if let Some(entry) = idx.domains.get_mut(&domain) {
                entry.cookies.retain(|m| m.key != key);
                if entry.cookies.is_empty() {
                    true
                } else {
                    entry.generation = generation;
                    entry.updated = now;
                    false
                }
            } else {
                false
            };
            if remove_domain {
                idx.domains.remove(&domain);
                idx.push_tombstone(now, Tombstone::Domain(domain));
            }
            idx.push_tombstone(now, Tombstone::Cookie(key));
        } else {
            if raw != domain {
                idx.policy.rules.retain(|r| {
                    normalize_domain(r.pattern.trim_start_matches("*.")).as_deref()
                        != Ok(raw.as_str())
                });
            }
            idx.set_rule(&domain, Verdict::Revoke);
            Self::purge_where(&mut idx, now, |d, _| rule_matches(&domain, d));
            idx.mark_reviewed(&domain);
        }
        idx.prune_seen_for_policy(&hard);
        idx.prune_tombstones(now);
        Ok(())
    }

    fn remove(&self, domain: &str) -> Result<bool, StoreError> {
        let exact = normalize_site_input(domain)?;
        let hard = self.hard_refs();
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let has = |idx: &CookieIndex, d: &str| {
            idx.policy.rules.iter().any(|r| r.pattern == d)
                || idx.policy.revoked.iter().any(|k| k.domain == d)
                || idx.domains.contains_key(d)
        };
        let domain = if has(&idx, &exact) {
            exact
        } else {
            let stripped = strip_www(exact);
            if has(&idx, &stripped) {
                stripped
            } else {
                return Ok(false);
            }
        };
        idx.policy.rules.retain(|r| r.pattern != domain);
        idx.policy.revoked.retain(|k| k.domain != domain);
        idx.mark_reviewed(&domain);
        idx.bump_generation();
        idx.bump_policy();
        let policy = idx.policy.clone();
        Self::purge_where(&mut idx, now, |d, _| {
            rule_matches(&domain, d) && policy.domain_status(d, &hard) != Status::Kept
        });
        idx.prune_seen_for_policy(&hard);
        idx.prune_tombstones(now);
        Ok(true)
    }

    fn revoke_all(&self) -> Result<usize, StoreError> {
        let hard = self.hard_refs();
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.bump_generation();
        idx.bump_policy();
        let n = idx.domains.len();
        idx.domains.clear();
        idx.push_tombstone(now, Tombstone::All);
        idx.policy.mode = Mode::Allowlist;
        for r in &mut idx.policy.rules {
            r.verdict = Verdict::Revoke;
        }
        idx.prune_seen_for_policy(&hard);
        idx.prune_tombstones(now);
        Ok(n)
    }

    fn set_role(
        &self,
        client: &str,
        role: Role,
        browser: Option<Browser>,
    ) -> Result<(), StoreError> {
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        let m = idx.machines.entry(client.to_owned()).or_default();
        m.role = role;
        m.browser = browser;
        if !role.sinks() {
            m.sink = None;
        }
        idx.bump_generation();
        idx.bump_policy();
        if !role.sources() {
            Self::purge_where(&mut idx, now, |_, e| e.source == client);
        }
        idx.prune_tombstones(now);
        Ok(())
    }

    fn set_mode(&self, mode: Mode) -> Result<(), StoreError> {
        let hard = self.hard_refs();
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.policy.mode = mode;
        idx.bump_generation();
        idx.bump_policy();
        if mode == Mode::Allowlist {
            let policy = idx.policy.clone();
            Self::purge_where(&mut idx, now, |d, _| {
                policy.domain_status(d, &hard) != Status::Kept
            });
            idx.prune_seen_for_policy(&hard);
        }
        idx.prune_tombstones(now);
        Ok(())
    }

    fn on(&self) -> Result<(), StoreError> {
        let hard = self.hard_refs();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.apply_on(&hard);
        Ok(())
    }

    fn off(&self) -> Result<(), StoreError> {
        let hard = self.hard_refs();
        let now = self.now();
        let mut idx = self.inner.lock().unwrap_or_else(PoisonError::into_inner);
        idx.bump_generation();
        idx.bump_policy();
        idx.domains.clear();
        idx.push_tombstone(now, Tombstone::All);
        for m in idx.machines.values_mut() {
            m.role = Role::Off;
            m.sink = None;
        }
        idx.prune_seen_for_policy(&hard);
        idx.prune_tombstones(now);
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::cookies::SameSite;

    fn meta(domain: &str, name: &str) -> CookieMeta {
        CookieMeta {
            key: CookieKey {
                domain: domain.into(),
                name: name.into(),
                path: "/".into(),
            },
            host_only: false,
            secure: true,
            http_only: true,
            same_site: SameSite::Lax,
            expires: Some(2_000_000),
            bound_hint: false,
        }
    }

    fn entry(source: &str, cookies: Vec<CookieMeta>) -> DomainEntry {
        DomainEntry {
            cookies,
            source: source.into(),
            updated: 1_000_000,
            generation: 1,
        }
    }

    /// Reusable port contract check over `&dyn CookieStore`: verifies the core policy,
    /// role, mode, hard-block, removal, and on/off guarantees without touching disk or axum.
    fn assert_port_contract(store: &dyn CookieStore) {
        assert_eq!(store.hub_host(), "hub.example.ts.net");
        assert_eq!(store.hard_block_hosts(), ["hub.example.ts.net"]);

        // Hard-blocked host and malformed inputs are refused.
        assert!(matches!(
            store.keep("hub.example.ts.net", None),
            Err(StoreError::Bad(_))
        ));
        assert!(matches!(
            store.keep("sub.hub.example.ts.net", None),
            Err(StoreError::Bad(_))
        ));
        assert!(matches!(
            store.keep("127.0.0.1", None),
            Err(StoreError::Bad(_))
        ));

        // Pasted URLs normalize and strip leading `www.`.
        store
            .keep(" https://www.Linear.App:443/inbox?x=1 ", None)
            .unwrap();
        let idx = store.index().unwrap();
        assert_eq!(
            idx.policy
                .domain_status("linear.app", &["hub.example.ts.net"]),
            Status::Kept
        );
        assert_eq!(
            idx.policy
                .domain_status("www.linear.app", &["hub.example.ts.net"]),
            Status::Kept
        );
        assert!(idx.policy.rules.iter().any(|r| r.pattern == "linear.app"));

        // Roles & policy_answer respect `enabled`.
        store
            .set_role("laptop", Role::Source, Some(Browser::Chrome))
            .unwrap();
        let on_ans = store.policy_answer("laptop", true).unwrap();
        assert!(on_ans.enabled);
        assert_eq!(on_ans.role, Role::Source);
        assert_eq!(on_ans.browser, Some(Browser::Chrome));
        assert_eq!(on_ans.hard_block_hosts, ["hub.example.ts.net"]);
        let off_ans = store.policy_answer("laptop", false).unwrap();
        assert!(!off_ans.enabled);
        assert_eq!(off_ans.role, Role::Off);

        // Single-cookie revoke and re-keep.
        store
            .revoke("linear.app", Some(CookieTarget::new("sid", "/")))
            .unwrap();
        let idx = store.index().unwrap();
        assert!(idx.policy.revoked.contains(&CookieKey {
            domain: "linear.app".into(),
            name: "sid".into(),
            path: "/".into(),
        }));
        store
            .keep("linear.app", Some(CookieTarget::new("sid", "/")))
            .unwrap();
        assert_eq!(
            store.index().unwrap().policy.revoked,
            Vec::<CookieKey>::new()
        );

        // Remove returns true once, then false as a no-op.
        assert!(store.remove("https://www.linear.app/settings").unwrap());
        assert!(!store.remove("linear.app").unwrap());
        assert_eq!(store.index().unwrap().policy.rules, Vec::<Rule>::new());

        // Mode switch to Blocklist, revoke a domain, then revoke_all resets to Allowlist.
        store.set_mode(Mode::Blocklist).unwrap();
        assert_eq!(store.index().unwrap().policy.mode, Mode::Blocklist);
        store.keep("github.com", None).unwrap();
        let _ = store.revoke_all().unwrap();
        let idx = store.index().unwrap();
        assert_eq!(idx.policy.mode, Mode::Allowlist);
        assert!(
            idx.policy
                .rules
                .iter()
                .all(|r| r.verdict == Verdict::Revoke)
        );
        assert_eq!(idx.tombstones.last().unwrap().what, Tombstone::All);

        // Turning off clears roles and emits Tombstone::All, while keeping policy rules.
        let rules_before = idx.policy.rules.clone();
        store.on().unwrap();
        let ver_after_on = store.index().unwrap().policy.version;
        store.off().unwrap();
        let idx = store.index().unwrap();
        assert!(idx.policy.version > ver_after_on);
        assert_eq!(idx.machines["laptop"].role, Role::Off);
        assert_eq!(idx.policy.rules, rules_before);
        assert_eq!(idx.tombstones.last().unwrap().what, Tombstone::All);
    }

    #[test]
    fn memory_store_satisfies_port_contract() {
        let store = MemoryCookieStore::with_hub_host("hub.example.ts.net");
        assert_port_contract(&store);
    }

    #[test]
    fn memory_store_purges_domains_and_prunes_seen_on_revoke_role_and_mode() {
        let store = MemoryCookieStore::with_hub_host("hub.example.ts.net");
        store.set_role("src", Role::Source, None).unwrap();
        store.set_mode(Mode::Blocklist).unwrap();
        store.seed_domain(
            "github.com",
            entry(
                "src",
                vec![meta("github.com", "a"), meta("github.com", "b")],
            ),
        );
        store.seed_domain("gitlab.com", entry("src", vec![meta("gitlab.com", "sid")]));
        store.seed_seen(
            "gitlab.com",
            Seen {
                by: BTreeMap::from([("src".into(), 1)]),
                first: 10,
                last: 20,
                reviewed: false,
            },
        );

        // Revoking one cookie removes only that cookie metadata and emits Tombstone::Cookie.
        store
            .revoke("github.com", Some(CookieTarget::new("a", "/")))
            .unwrap();
        let idx = store.index().unwrap();
        assert_eq!(idx.domains["github.com"].cookies.len(), 1);
        assert_eq!(idx.domains["github.com"].cookies[0].key.name, "b");
        assert!(matches!(
            idx.tombstones.last().map(|s| &s.what),
            Some(Tombstone::Cookie(k)) if k.name == "a"
        ));

        // Revoking the last cookie purges the domain too (Domain tombstone before Cookie).
        store
            .revoke("github.com", Some(CookieTarget::new("b", "/")))
            .unwrap();
        let idx = store.index().unwrap();
        assert!(!idx.domains.contains_key("github.com"));
        let n = idx.tombstones.len();
        assert_eq!(
            idx.tombstones[n - 2].what,
            Tombstone::Domain("github.com".into())
        );
        assert!(matches!(
            &idx.tombstones[n - 1].what,
            Tombstone::Cookie(k) if k.name == "b"
        ));

        // Switching to Allowlist purges non-allowlisted domains and prunes non-allowlisted seen.
        store.set_mode(Mode::Allowlist).unwrap();
        let idx = store.index().unwrap();
        assert!(!idx.domains.contains_key("gitlab.com"));
        assert!(!idx.seen.contains_key("gitlab.com"));

        // Turning off a source role purges domains sourced by that machine.
        store.keep("linear.app", None).unwrap();
        store.seed_domain("linear.app", entry("src", vec![meta("linear.app", "s")]));
        store.set_role("src", Role::Sink, None).unwrap();
        assert!(!store.index().unwrap().domains.contains_key("linear.app"));
    }

    #[test]
    fn site_input_normalizes_urls_and_strips_www() {
        assert_eq!(
            normalize_site_input(" https://GitHub.COM:443/settings?a=1#top ").as_deref(),
            Ok("github.com")
        );
        assert_eq!(strip_www("www.example.com".into()), "example.com");
        assert_eq!(strip_www("www.com".into()), "www.com");
    }

    #[test]
    fn old_tombstones_advance_floor() {
        let mut idx = CookieIndex::default();
        for g in 1..=1005 {
            idx.tombstones.push(Stone {
                generation: g,
                at: 0,
                what: Tombstone::All,
            });
        }
        idx.prune_tombstones(10);
        assert_eq!(idx.tombstones.len(), STONE_COUNT);
        assert_eq!(idx.floor, 5);
        idx.prune_tombstones(STONE_AGE + 1);
        assert_eq!(idx.tombstones, Vec::<Stone>::new());
        assert_eq!(idx.floor, 1005);
    }

    #[test]
    fn index_json_round_trip_is_stable() {
        let store = MemoryCookieStore::with_hub_host("hub.example.ts.net");
        store.keep("github.com", None).unwrap();
        store
            .set_role("m1", Role::Both, Some(Browser::Firefox))
            .unwrap();
        let idx = store.index().unwrap();
        let json = serde_json::to_string(&idx).unwrap();
        let back: CookieIndex = serde_json::from_str(&json).unwrap();
        assert_eq!(back, idx);
    }
}
