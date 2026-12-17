//! Cookie sync's operations on the index and the vault, with no axum types, plus the
//! [`CookieStore`] port implementation for [`CookieHub`]. Each operation runs on a copy of
//! the index inside [`CookieHub::run_sync`] / [`CookieHub::run_with_notify`], which writes
//! `index.json` when the operation says it changed and keeps the copy only then. Every
//! change a sink must hear of raises `generation`; every policy or role change raises
//! `policy.version` too.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::PoisonError;

use mixtape_core::cookies::port::{
    CookieStore, CookieTarget, StoreError, normalize_site_input, strip_www,
};
use mixtape_core::cookies::{
    self as core, Browser, CookieKey, CookieMeta, Mode, PolicyAnswer, Role, Status, Tombstone,
    Verdict,
};
use mixtape_keystore::{KeystoreError, Secret, Vault};

use super::wire::{OutCookie, SyncAnswer, SyncRequest};
use super::{CookieHub, DomainEntry, HARD_BLOCK_NAMES, Index, Seen, entry_name, seal};

/// The most domains the seen inventory remembers.
const SEEN_MAX: usize = 10_000;

/// What an operation needs besides the index.
#[derive(Debug)]
pub(crate) struct Ctx<'a> {
    pub vault: &'a Vault,
    pub hard: Vec<&'a str>,
    pub now: i64,
}

fn vault_err(e: &KeystoreError) -> StoreError {
    // A vault error names at most an entry's hash, never what it holds.
    tracing::warn!("cookie vault: {e}");
    StoreError::Failed("the cookie vault couldn't be read or written".to_owned())
}

type Done<T> = Result<(T, bool), StoreError>;

/// What a push did.
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Pushed {
    pub accepted: usize,
    pub dropped: usize,
    /// True when machine metadata, observed domains/counts, or sealed cookie entries
    /// actually changed (false when only `last_push` timestamp updated).
    pub changed: bool,
}

/// Removes a domain's bundle and entry, and tells sinks.
fn purge(idx: &mut Index, cx: &Ctx<'_>, domain: &str) -> Result<(), StoreError> {
    cx.vault
        .remove(&entry_name(domain))
        .map_err(|e| vault_err(&e))?;
    idx.domains.remove(domain);
    idx.push_tombstone(cx.now, Tombstone::Domain(domain.to_owned()));
    Ok(())
}

/// Removes every domain `drop` picks.
fn purge_where(
    idx: &mut Index,
    cx: &Ctx<'_>,
    drop: impl Fn(&str, &DomainEntry) -> bool,
) -> Result<usize, StoreError> {
    let gone: Vec<String> = idx
        .domains
        .iter()
        .filter(|(d, e)| drop(d, e))
        .map(|(d, _)| d.clone())
        .collect();
    for d in &gone {
        purge(idx, cx, d)?;
    }
    Ok(gone.len())
}

/// Records which domains `client` has cookies for (counts only), and forgets it for the
/// ones it no longer lists. In Allowlist mode, non-allowlisted domains are dropped without
/// ever being stored. Answers `(domains, changed)` where `changed` is true only if the
/// observed domain set or per-client cookie counts changed (not just the timestamp).
fn record_seen(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    seen: &[mixtape_core::cookies::SeenDomain],
    partial: bool,
    allow_empty_snapshot: bool,
) -> (BTreeSet<String>, bool) {
    // What the source has, counts only.
    let mut seen_now = BTreeSet::new();
    let mut changed = false;
    for s in seen {
        let Ok(d) = core::normalize_domain(&s.domain) else {
            continue;
        };
        if !idx.policy.may_observe(&d, &cx.hard) {
            continue;
        }
        let e = idx.seen.entry(d.clone()).or_insert_with(|| {
            changed = true;
            Seen {
                first: cx.now,
                ..Seen::default()
            }
        });
        if e.by.insert(client.to_owned(), s.cookies) != Some(s.cookies) {
            changed = true;
        }
        e.last = cx.now;
        seen_now.insert(d);
    }
    if !partial && (!seen_now.is_empty() || allow_empty_snapshot) {
        for (d, s) in &mut idx.seen {
            if !seen_now.contains(d) && s.by.remove(client).is_some() {
                changed = true;
            }
        }
    }

    (seen_now, changed)
}

/// A domain's sealed bundle, or None when there is none or its file can't be read or
/// decrypted: one damaged file never stops the other domains syncing, and the next push
/// of that domain writes it afresh. The warning names the file (a hash), never the domain.
fn bundle(cx: &Ctx<'_>, name: &str) -> Option<Secret<Vec<u8>>> {
    cx.vault.get(name).unwrap_or_else(|_| {
        tracing::warn!(
            file = name,
            "a cookie bundle couldn't be read; it is skipped"
        );
        None
    })
}

/// Seals one domain's pushed cookies, unless the vault already holds exactly them.
/// Answers whether anything changed.
fn seal_domain(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    domain: String,
    cookies: BTreeMap<CookieKey, (CookieMeta, Secret<String>)>,
    generation: u64,
) -> Result<bool, StoreError> {
    let mut metas = Vec::with_capacity(cookies.len());
    let mut items = Vec::with_capacity(cookies.len());
    for (key, (meta, value)) in cookies {
        metas.push(meta);
        items.push((key, value));
    }
    let sealed = seal::encode(&domain, &items);
    let name = entry_name(&domain);
    let same_bundle = bundle(cx, &name).is_some_and(|old| seal::same(&old, &sealed));
    let same_meta = idx.domains.get(&domain).is_some_and(|e| e.cookies == metas);
    if same_bundle && same_meta {
        return Ok(false);
    }
    if !same_bundle {
        cx.vault.put(&name, &sealed).map_err(|e| vault_err(&e))?;
    }
    idx.domains.insert(
        domain,
        DomainEntry {
            cookies: metas,
            source: client.to_owned(),
            updated: cx.now,
            generation,
        },
    );
    Ok(true)
}

/// Updates a machine's reported consent, browsers, and sink/source readiness. Returns
/// `(persist, capture)` where `capture` is true only when both keys allow source reading.
fn update_machine(idx: &mut Index, client: &str, req: &SyncRequest) -> (bool, bool) {
    let browsers = req.browsers();
    let m = idx.machines.entry(client.to_owned()).or_default();
    let mut persist = m.consent != req.consent || m.browsers != browsers;
    m.consent = req.consent;
    m.browsers = browsers;
    if !m.role.sinks() && m.sink.is_some() {
        m.sink = None;
        persist = true;
    } else if m.role.sinks() && req.sink.is_some() && m.sink != req.sink {
        m.sink = req.sink;
        persist = true;
    }
    if !req.consent.source && m.source.is_some() {
        m.source = None;
        persist = true;
    } else if req.source.is_some() && m.source != req.source {
        m.source = req.source;
        persist = true;
    }
    (persist, m.role.sources() && req.consent.source)
}

/// A source's sync: records what it said about itself and its browser, takes what it
/// pushed when the owner's role and its own consent both allow capture, and seals each
/// domain that changed. Cookies the policy refuses (the hub's own host and session among
/// them), expired ones and malformed ones are dropped without a word.
pub(crate) fn push(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    req: &mut SyncRequest,
) -> Done<Pushed> {
    let mut persist = idx.prune_seen_for_policy(&cx.hard);
    let (changed_machine, capture) = update_machine(idx, client, req);
    persist |= changed_machine;
    let mut state_changed = persist;
    let Some(cookies) = req.cookies.take() else {
        return Ok((
            Pushed {
                changed: state_changed,
                ..Pushed::default()
            },
            persist,
        ));
    };
    if !capture {
        return Ok((
            Pushed {
                accepted: 0,
                dropped: cookies.len(),
                changed: state_changed,
            },
            persist,
        ));
    }
    if cookies.len() > core::MAX_COOKIES_PER_PUSH || req.seen.len() > core::MAX_DOMAINS {
        return Err(StoreError::Bad(format!(
            "A push carries at most {} cookies over {} domains.",
            core::MAX_COOKIES_PER_PUSH,
            core::MAX_DOMAINS
        )));
    }
    if let Some(m) = idx.machines.get_mut(client) {
        m.last_push = Some(cx.now);
    }
    persist = true;

    let (seen_now, seen_changed) = record_seen(
        idx,
        cx,
        client,
        &req.seen,
        req.partial,
        idx.policy.mode == Mode::Allowlist && cookies.is_empty(),
    );
    state_changed |= seen_changed;
    let empty_allowlist_snapshot =
        idx.policy.mode == Mode::Allowlist && cookies.is_empty() && seen_now.is_empty();

    // What it pushed, by domain, one per key (the last one sent wins).
    let mut out = Pushed::default();
    let mut groups: BTreeMap<String, BTreeMap<CookieKey, (CookieMeta, Secret<String>)>> =
        BTreeMap::new();
    for c in cookies {
        let ok = c.meta.validate(seal::value_len(&c.value)).is_ok()
            && seal::value_ok(&c.value)
            && !core::expired(&c.meta, cx.now)
            && idx.policy.decides(&c.meta.key, &cx.hard, HARD_BLOCK_NAMES) == Verdict::Keep;
        if !ok {
            out.dropped += 1;
            continue;
        }
        let mut meta = c.meta;
        meta.bound_hint =
            meta.bound_hint || core::may_be_device_bound(&meta.key.domain, &meta.key.name);
        groups
            .entry(meta.key.domain.clone())
            .or_default()
            .insert(meta.key.clone(), (meta, c.value));
    }
    if groups.len() > core::MAX_DOMAINS {
        return Err(StoreError::Bad(format!(
            "A push carries at most {} domains.",
            core::MAX_DOMAINS
        )));
    }

    let generation = idx.generation + 1;
    let mut changed = false;
    let pushed: BTreeSet<String> = groups.keys().cloned().collect();
    for (domain, cookies) in groups {
        out.accepted += cookies.len();
        changed |= seal_domain(idx, cx, client, domain, cookies, generation)?;
    }
    if changed {
        idx.generation = generation;
    }
    // A domain this source sent before that its browser no longer has (full snapshots only).
    if !req.partial && (!seen_now.is_empty() || empty_allowlist_snapshot) {
        changed |= purge_gone_domains(idx, cx, client, &pushed, &seen_now, changed)?;
    }
    let seen_before_tidy = idx.seen.len();
    tidy_seen(idx, &cx.hard);
    state_changed |= idx.seen.len() != seen_before_tidy;
    idx.prune_tombstones(cx.now);
    out.changed = state_changed || changed;
    Ok((out, persist))
}

/// Drops domains `client` used to own that are absent from its latest full snapshot.
fn purge_gone_domains(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    pushed: &BTreeSet<String>,
    seen_now: &BTreeSet<String>,
    already_bumped: bool,
) -> Result<bool, StoreError> {
    let gone: Vec<String> = idx
        .domains
        .iter()
        .filter(|(d, e)| e.source == client && !pushed.contains(*d) && !seen_now.contains(*d))
        .map(|(d, _)| d.clone())
        .collect();
    if gone.is_empty() {
        return Ok(false);
    }
    if !already_bumped {
        idx.bump_generation();
    }
    for d in &gone {
        purge(idx, cx, d)?;
    }
    Ok(true)
}

/// Forgets seen domains no source has any more and Mixtape holds nothing of (plus anything
/// the current policy forbids observing), and keeps the inventory bounded.
fn tidy_seen(idx: &mut Index, hard: &[&str]) {
    let Index {
        seen,
        domains,
        policy,
        ..
    } = idx;
    seen.retain(|d, s| {
        policy.may_observe(d, hard)
            && (!s.by.is_empty()
                || domains.contains_key(d)
                || policy.rules.iter().any(|r| r.pattern == *d))
    });
    while seen.len() > SEEN_MAX {
        let oldest = seen
            .iter()
            .filter(|(d, _)| !domains.contains_key(*d))
            .min_by_key(|(_, s)| s.last)
            .map(|(d, _)| d.clone());
        match oldest {
            Some(d) => {
                seen.remove(&d);
            }
            None => break,
        }
    }
}

/// What a sink gets: everything (`full`) when it is new, behind the tombstones or ahead
/// of this hub, else what changed since `since`. Receiving cookies is hub-controlled: any
/// machine whose hub role is `Sink` or `Both` while cookie sync is enabled gets them; a
/// machine that isn't a sink, or a hub with cookie sync off, gets only "remove everything
/// you injected".
pub(crate) fn answer(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    req: &SyncRequest,
    policy: mixtape_core::cookies::PolicyAnswer,
    pushed: Pushed,
) -> SyncAnswer {
    let generation = idx.generation;
    let m = idx.machines.entry(client.to_owned()).or_default();
    m.last_sync = Some(cx.now);
    let mut a = SyncAnswer {
        protocol: core::PROTOCOL,
        enabled: policy.enabled,
        role: policy.role,
        browser: policy.browser,
        policy,
        accepted: pushed.accepted,
        dropped: pushed.dropped,
        generation,
        full: false,
        domains: Vec::new(),
        cookies: Vec::new(),
        delete: Vec::new(),
    };
    if !(a.enabled && m.role.sinks()) {
        a.delete.push(Tombstone::All);
        return a;
    }
    m.applied = req.since;
    let since = req.since;
    a.full = since == 0 || since < idx.floor || since > generation;
    let names: Vec<String> = idx
        .domains
        .iter()
        .filter(|(_, e)| e.source != client && (a.full || e.generation > since))
        .map(|(d, _)| d.clone())
        .collect();
    if !a.full {
        a.delete = idx
            .tombstones
            .iter()
            .filter(|s| s.generation > since)
            .map(|s| s.what.clone())
            .collect();
    }
    for domain in names {
        let Some(entry) = idx.domains.get(&domain) else {
            continue;
        };
        let Some(bundle) = bundle(cx, &entry_name(&domain)) else {
            continue;
        };
        let Some(items) = seal::decode(&domain, &bundle) else {
            tracing::warn!("a cookie bundle couldn't be read; it is skipped");
            continue;
        };
        for (key, value) in items {
            let Some(meta) = entry.cookies.iter().find(|m| m.key == key) else {
                continue;
            };
            let keep = !core::expired(meta, cx.now)
                && idx.policy.decides(&key, &cx.hard, HARD_BLOCK_NAMES) == Verdict::Keep;
            if keep {
                a.cookies.push(OutCookie {
                    meta: meta.clone(),
                    value,
                });
            }
        }
        a.domains.push(domain);
    }
    a
}

/// Keeps a domain (a rule that syncs it and its subdomains) or, with `cookie`, lets one
/// revoked cookie sync again (keeping its domain too if it wasn't).
///
/// When keeping a website domain (`cookie.is_none()`), a leading `www.` is stripped when
/// there is a parent domain behind it (`www.example.com` → `example.com`) so pasted URLs
/// match cookies set on both `.example.com` and `www.example.com`.
pub(crate) fn keep(
    idx: &mut Index,
    cx: &Ctx<'_>,
    domain: &str,
    cookie: Option<CookieTarget>,
) -> Done<()> {
    idx.apply_keep(domain, cookie, &cx.hard)?;
    Ok(((), true))
}

/// Revokes a domain (a rule that stops it and its subdomains, and their bundles removed
/// now) or one cookie. Sinks remove them at their next sync. The session stays valid at
/// the site until the owner signs out there.
///
/// When revoking a website domain (`cookie.is_none()`), a leading `www.` is stripped when
/// there is a parent domain behind it (`www.bank.com` → `bank.com`) so pasted URLs block
/// cookies on `.bank.com` and all subdomains as well as `www.bank.com`.
pub(crate) fn revoke(
    idx: &mut Index,
    cx: &Ctx<'_>,
    domain: &str,
    cookie: Option<CookieTarget>,
) -> Done<()> {
    let raw = normalize_site_input(domain)?;
    let domain = if cookie.is_none() {
        strip_www(raw.clone())
    } else {
        raw.clone()
    };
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
        if idx.domains.contains_key(&domain) {
            let name = entry_name(&domain);
            let rest: Vec<(CookieKey, Secret<String>)> = match bundle(cx, &name) {
                Some(bundle) => seal::decode(&domain, &bundle)
                    .unwrap_or_default()
                    .into_iter()
                    .filter(|(k, _)| *k != key)
                    .collect(),
                None => Vec::new(),
            };
            if rest.is_empty() {
                purge(idx, cx, &domain)?;
            } else {
                cx.vault
                    .put(&name, &seal::encode(&domain, &rest))
                    .map_err(|e| vault_err(&e))?;
                let generation = idx.generation;
                if let Some(e) = idx.domains.get_mut(&domain) {
                    e.cookies.retain(|m| m.key != key);
                    e.generation = generation;
                    e.updated = cx.now;
                }
            }
        }
        idx.push_tombstone(cx.now, Tombstone::Cookie(key));
    } else {
        if raw != domain {
            idx.policy.rules.retain(|r| {
                core::normalize_domain(r.pattern.trim_start_matches("*.")).as_deref()
                    != Ok(raw.as_str())
            });
        }
        idx.set_rule(&domain, Verdict::Revoke);
        purge_where(idx, cx, |d, _| core::rule_matches(&domain, d))?;
        idx.mark_reviewed(&domain);
    }
    idx.prune_seen_for_policy(&cx.hard);
    idx.prune_tombstones(cx.now);
    Ok(((), true))
}

/// Removes an explicit rule for a domain (and any per-cookie revocations on it), purging
/// any stored cookies that are no longer kept and telling sinks to delete them.
pub(crate) fn remove(idx: &mut Index, cx: &Ctx<'_>, domain: &str) -> Done<()> {
    let exact = normalize_site_input(domain)?;
    let has = |idx: &Index, d: &str| {
        idx.policy.rules.iter().any(|r| r.pattern == d)
            || idx.policy.revoked.iter().any(|k| k.domain == d)
            || idx.domains.contains_key(d)
    };
    let domain = if has(idx, &exact) {
        exact
    } else {
        let stripped = strip_www(exact);
        if has(idx, &stripped) {
            stripped
        } else {
            return Ok(((), false));
        }
    };
    idx.policy.rules.retain(|r| r.pattern != domain);
    idx.policy.revoked.retain(|k| k.domain != domain);
    idx.mark_reviewed(&domain);
    idx.bump_generation();
    idx.bump_policy();
    let policy = idx.policy.clone();
    let hard = cx.hard.clone();
    purge_where(idx, cx, |d, _| {
        core::rule_matches(&domain, d) && policy.domain_status(d, &hard) != Status::Kept
    })?;
    idx.prune_seen_for_policy(&cx.hard);
    idx.prune_tombstones(cx.now);
    Ok(((), true))
}

/// Revokes everything: the vault emptied, every keeping rule turned into a revoking one,
/// the policy back to an allowlist, and every sink told to remove all it injected.
pub(crate) fn revoke_all(idx: &mut Index, cx: &Ctx<'_>) -> Done<usize> {
    idx.bump_generation();
    idx.bump_policy();
    cx.vault.clear().map_err(|e| vault_err(&e))?;
    let n = idx.domains.len();
    idx.domains.clear();
    idx.push_tombstone(cx.now, Tombstone::All);
    idx.policy.mode = Mode::Allowlist;
    for r in &mut idx.policy.rules {
        r.verdict = Verdict::Revoke;
    }
    idx.prune_seen_for_policy(&cx.hard);
    idx.prune_tombstones(cx.now);
    Ok((n, true))
}

/// What the owner lets one machine do, and which browser it reads. A machine that stops
/// being a source has what it sent removed.
pub(crate) fn set_role(
    idx: &mut Index,
    cx: &Ctx<'_>,
    client: &str,
    role: Role,
    browser: Option<Browser>,
) -> Done<()> {
    let m = idx.machines.entry(client.to_owned()).or_default();
    m.role = role;
    m.browser = browser;
    if !role.sinks() {
        m.sink = None;
    }
    idx.bump_generation();
    idx.bump_policy();
    if !role.sources() {
        purge_where(idx, cx, |_, e| e.source == client)?;
    }
    idx.prune_tombstones(cx.now);
    Ok(((), true))
}

/// Allowlist or blocklist. Moving to an allowlist removes what it no longer keeps and
/// prunes any non-allowlisted `seen` history.
pub(crate) fn set_mode(idx: &mut Index, cx: &Ctx<'_>, mode: Mode) -> Done<()> {
    idx.policy.mode = mode;
    idx.bump_generation();
    idx.bump_policy();
    if mode == Mode::Allowlist {
        let policy = idx.policy.clone();
        let hard = cx.hard.clone();
        purge_where(idx, cx, |d, _| {
            policy.domain_status(d, &hard) != Status::Kept
        })?;
        idx.prune_seen_for_policy(&cx.hard);
    }
    idx.prune_tombstones(cx.now);
    Ok(((), true))
}

/// Cookie sync turned off: the vault emptied, every machine's role off, and every sink
/// told to remove all it injected. The policy's rules stay for when it comes back on.
pub(crate) fn off(idx: &mut Index, cx: &Ctx<'_>) -> Done<()> {
    idx.bump_generation();
    idx.bump_policy();
    cx.vault.clear().map_err(|e| vault_err(&e))?;
    idx.domains.clear();
    idx.push_tombstone(cx.now, Tombstone::All);
    for m in idx.machines.values_mut() {
        m.role = Role::Off;
        m.sink = None;
    }
    idx.prune_seen_for_policy(&cx.hard);
    idx.prune_tombstones(cx.now);
    Ok(((), true))
}

/// Cookie sync turned on: machines asking `?v=` hear of it.
#[allow(
    clippy::unnecessary_wraps,
    reason = "every operation has the shape `CookieHub::run_sync` takes"
)]
pub(crate) fn on(idx: &mut Index, cx: &Ctx<'_>) -> Done<()> {
    idx.apply_on(&cx.hard);
    Ok(((), true))
}

impl CookieStore for CookieHub {
    fn index(&self) -> Result<Index, StoreError> {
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
        Ok(self.policy_answer_for(&idx, client, enabled))
    }

    fn keep(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = keep(idx, cx, domain, cookie)?;
            Ok(((), persist, persist))
        })
    }

    fn revoke(&self, domain: &str, cookie: Option<CookieTarget>) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = revoke(idx, cx, domain, cookie)?;
            Ok(((), persist, persist))
        })
    }

    fn remove(&self, domain: &str) -> Result<bool, StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = remove(idx, cx, domain)?;
            Ok((persist, persist, persist))
        })
    }

    fn revoke_all(&self) -> Result<usize, StoreError> {
        self.run_sync(|idx, cx| {
            let (n, persist) = revoke_all(idx, cx)?;
            Ok((n, persist, persist))
        })
    }

    fn set_role(
        &self,
        client: &str,
        role: Role,
        browser: Option<Browser>,
    ) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = set_role(idx, cx, client, role, browser)?;
            Ok(((), persist, persist))
        })
    }

    fn set_mode(&self, mode: Mode) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = set_mode(idx, cx, mode)?;
            Ok(((), persist, persist))
        })
    }

    fn on(&self) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = on(idx, cx)?;
            Ok(((), persist, persist))
        })
    }

    fn off(&self) -> Result<(), StoreError> {
        self.run_sync(|idx, cx| {
            let ((), persist) = off(idx, cx)?;
            Ok(((), persist, persist))
        })
    }
}

#[cfg(test)]
#[allow(clippy::many_single_char_names)]
mod tests {
    use super::*;
    use crate::cookies::wire::InCookie;
    use mixtape_core::cookies::{Consent, SameSite, SeenDomain};

    const CANARY: &str = "canary-value-not-real-91c2";

    struct T {
        _tmp: tempfile::TempDir,
        vault: Vault,
        idx: Index,
    }

    fn setup() -> T {
        let tmp = tempfile::tempdir().unwrap();
        let ks = mixtape_keystore::Keystore::open(tmp.path()).unwrap();
        let vault = ks.vault(&tmp.path().join("vault"), 1 << 20).unwrap();
        T {
            _tmp: tmp,
            vault,
            idx: Index::default(),
        }
    }

    fn cx(vault: &Vault) -> Ctx<'_> {
        Ctx {
            vault,
            hard: vec!["hub.example.ts.net"],
            now: 1_000_000,
        }
    }

    fn cookie(domain: &str, name: &str, value: &str) -> InCookie {
        InCookie {
            meta: CookieMeta {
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
                source_scheme: core::SourceScheme::Unspecified,
            },
            value: Secret::new(value.to_owned()),
        }
    }

    fn request(cookies: Vec<InCookie>, consent: Consent, since: u64) -> SyncRequest {
        let mut seen: Vec<SeenDomain> = cookies
            .iter()
            .map(|c| SeenDomain {
                domain: c.meta.key.domain.clone(),
                cookies: 1,
            })
            .collect();
        seen.dedup();
        SyncRequest {
            protocol: 1,
            consent,
            browsers: vec!["chrome".into()],
            since,
            seen,
            cookies: Some(cookies),
            partial: false,
            sink: None,
            source: None,
        }
    }

    const BOTH: Consent = Consent {
        source: true,
        sink: true,
    };

    fn sync(t: &mut T, client: &str, req: &mut SyncRequest) -> SyncAnswer {
        let cx = Ctx {
            vault: &t.vault,
            hard: vec!["hub.example.ts.net"],
            now: 1_000_000,
        };
        let (pushed, _) = push(&mut t.idx, &cx, client, req).unwrap();
        let m = t.idx.machines.get(client).cloned().unwrap_or_default();
        let policy = mixtape_core::cookies::PolicyAnswer {
            protocol: 1,
            enabled: true,
            role: m.role,
            browser: m.browser,
            policy: t.idx.policy.clone(),
            hard_block_hosts: vec![],
            hard_block_names: vec![],
        };
        answer(&mut t.idx, &cx, client, req, policy, pushed)
    }

    fn values(a: &SyncAnswer) -> Vec<String> {
        a.cookies.iter().map(|c| c.value.expose().clone()).collect()
    }

    #[test]
    fn two_keys_start_capture_and_the_policy_filters() {
        let mut t = setup();
        // No role: nothing is taken, even with consent.
        let mut r = request(vec![cookie("github.com", "s", CANARY)], BOTH, 0);
        let a = sync(&mut t, "src", &mut r);
        assert_eq!((a.accepted, a.dropped), (0, 1));
        assert!(t.idx.domains.is_empty());
        // Role, no local consent: still nothing.
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        let mut r = request(
            vec![cookie("github.com", "s", CANARY)],
            Consent {
                source: false,
                sink: false,
            },
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut r).accepted, 0);
        // Both keys, but an empty allowlist keeps nothing and never records seen domains.
        let mut r = request(vec![cookie("github.com", "s", CANARY)], BOTH, 0);
        let a = sync(&mut t, "src", &mut r);
        assert_eq!((a.accepted, a.dropped), (0, 1));
        assert!(!t.idx.seen.contains_key("github.com"));
        // Kept: sealed and recorded in seen.
        let c = cx(&t.vault);
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        let mut r = request(vec![cookie("github.com", "s", CANARY)], BOTH, 0);
        assert_eq!(sync(&mut t, "src", &mut r).accepted, 1);
        assert!(t.idx.domains.contains_key("github.com"));
        assert!(t.idx.seen.contains_key("github.com"));
        assert!(!serde_json::to_string(&t.idx).unwrap().contains(CANARY));
    }

    #[test]
    fn one_damaged_bundle_skips_its_domain_only_and_a_fresh_push_mends_it() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_role(&mut t.idx, &c, "dst", Role::Sink, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        keep(&mut t.idx, &c, "gitlab.com", None).unwrap();
        let both = || {
            request(
                vec![
                    cookie("github.com", "s", CANARY),
                    cookie("gitlab.com", "t", "v2"),
                ],
                BOTH,
                0,
            )
        };
        sync(&mut t, "src", &mut both());
        // github.com's file damaged on disk.
        let file = t
            .vault
            .dir()
            .join(format!("{}.age", entry_name("github.com")));
        assert!(file.is_file());
        std::fs::write(&file, b"age-encryption.org/v1\nnot a real bundle").unwrap();

        // A sink still gets every other domain.
        let mut ask = request(vec![], BOTH, 0);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert_eq!(a.domains, ["gitlab.com"]);
        assert_eq!(values(&a), ["v2"]);

        // The same push again writes it afresh, and it syncs again.
        sync(&mut t, "src", &mut both());
        let mut ask = request(vec![], BOTH, 0);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert_eq!(a.domains, ["github.com", "gitlab.com"]);
        assert_eq!(values(&a), [CANARY, "v2"]);

        // Revoking one cookie of a damaged domain still works: it is purged.
        std::fs::write(&file, b"damaged again").unwrap();
        let c = cx(&t.vault);
        revoke(
            &mut t.idx,
            &c,
            "github.com",
            Some(CookieTarget::new("other", "/")),
        )
        .unwrap();
        assert!(!t.idx.domains.contains_key("github.com"));
        assert!(!file.exists());
        let mut ask = request(vec![], BOTH, 0);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert_eq!(a.domains, ["gitlab.com"]);
    }

    #[test]
    fn the_hub_itself_never_syncs() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Both, None).unwrap();
        set_mode(&mut t.idx, &c, Mode::Blocklist).unwrap();
        assert!(keep(&mut t.idx, &c, "hub.example.ts.net", None).is_err());
        let mut r = request(
            vec![
                cookie("hub.example.ts.net", "a", CANARY),
                cookie("x.hub.example.ts.net", "a", CANARY),
                cookie("github.com", crate::auth::COOKIE, CANARY),
                cookie("github.com", "ok", CANARY),
            ],
            BOTH,
            0,
        );
        let a = sync(&mut t, "src", &mut r);
        assert_eq!((a.accepted, a.dropped), (1, 3));
        assert_eq!(t.idx.domains.len(), 1);
        assert_eq!(t.idx.domains["github.com"].cookies.len(), 1);
        assert!(!t.idx.seen.contains_key("hub.example.ts.net"));
    }

    #[test]
    fn sinks_get_changes_then_tombstones() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_role(&mut t.idx, &c, "dst", Role::Sink, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        keep(&mut t.idx, &c, "gitlab.com", None).unwrap();
        let mut r = request(
            vec![
                cookie("github.com", "s", CANARY),
                cookie("gitlab.com", "t", "v2"),
            ],
            BOTH,
            0,
        );
        sync(&mut t, "src", &mut r);
        // A new sink gets everything.
        let mut ask = request(vec![], BOTH, 0);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert!(a.full);
        assert_eq!(a.domains, ["github.com", "gitlab.com"]);
        assert_eq!(values(&a), [CANARY, "v2"]);
        let g = a.generation;
        // Nothing changed: nothing sent.
        let mut ask = request(vec![], BOTH, g);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert!(!a.full && a.cookies.is_empty() && a.delete.is_empty());
        // The same push again changes nothing.
        let before = t.idx.generation;
        let mut r = request(
            vec![
                cookie("github.com", "s", CANARY),
                cookie("gitlab.com", "t", "v2"),
            ],
            BOTH,
            0,
        );
        sync(&mut t, "src", &mut r);
        assert_eq!(t.idx.generation, before);
        // Revoking a domain removes its bundle and tells the sink.
        let c = cx(&t.vault);
        revoke(&mut t.idx, &c, "github.com", None).unwrap();
        assert!(t.vault.get(&entry_name("github.com")).unwrap().is_none());
        let mut ask = request(vec![], BOTH, g);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert_eq!(a.delete, [Tombstone::Domain("github.com".into())]);
        // A source never gets its own cookies back, and a non-sink is told to remove all.
        let mut ask = request(vec![], BOTH, 0);
        ask.cookies = None;
        let a = sync(&mut t, "src", &mut ask);
        assert!(a.cookies.is_empty());
        assert_eq!(a.delete, [Tombstone::All]);
        // A hub-assigned sink receives cookies without needing local sink consent.
        let mut ask = request(vec![], Consent::default(), 0);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert!(a.full);
        assert_eq!(a.domains, ["gitlab.com"]);
        assert_eq!(values(&a), ["v2"]);
        assert_eq!(a.delete, Vec::<Tombstone>::new());
        // Once its hub role is turned Off, it gets nothing and is told to remove all.
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "dst", Role::Off, None).unwrap();
        let mut ask = request(vec![], BOTH, g);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert!(a.cookies.is_empty());
        assert_eq!(a.delete, [Tombstone::All]);
    }

    #[test]
    fn revoking_one_cookie_rewrites_the_bundle() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_role(&mut t.idx, &c, "dst", Role::Sink, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        let mut r = request(
            vec![
                cookie("github.com", "a", "va"),
                cookie("github.com", "b", "vb"),
            ],
            BOTH,
            0,
        );
        sync(&mut t, "src", &mut r);
        let g = t.idx.generation;
        let c = cx(&t.vault);
        revoke(
            &mut t.idx,
            &c,
            "github.com",
            Some(CookieTarget::new("a", "/")),
        )
        .unwrap();
        assert_eq!(t.idx.domains["github.com"].cookies.len(), 1);
        let mut ask = request(vec![], BOTH, g);
        ask.cookies = None;
        let a = sync(&mut t, "dst", &mut ask);
        assert_eq!(values(&a), ["vb"]);
        assert!(matches!(&a.delete[..], [Tombstone::Cookie(k)] if k.name == "a"));
        // A later push of the revoked cookie is dropped.
        let mut r = request(
            vec![
                cookie("github.com", "a", "va"),
                cookie("github.com", "b", "vb"),
            ],
            BOTH,
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut r).dropped, 1);
        // Keeping it again lets it back.
        let c = cx(&t.vault);
        keep(
            &mut t.idx,
            &c,
            "github.com",
            Some(CookieTarget::new("a", "/")),
        )
        .unwrap();
        let mut r = request(
            vec![
                cookie("github.com", "a", "va"),
                cookie("github.com", "b", "vb"),
            ],
            BOTH,
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut r).accepted, 2);
    }

    #[test]
    fn off_and_revoke_all_empty_the_vault() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Both, None).unwrap();
        set_mode(&mut t.idx, &c, Mode::Blocklist).unwrap();
        let mut r = request(vec![cookie("github.com", "a", "va")], BOTH, 0);
        sync(&mut t, "src", &mut r);
        assert_eq!(std::fs::read_dir(t.vault.dir()).unwrap().count(), 1);
        let c = cx(&t.vault);
        revoke_all(&mut t.idx, &c).unwrap();
        assert_eq!(std::fs::read_dir(t.vault.dir()).unwrap().count(), 0);
        assert_eq!(t.idx.policy.mode, Mode::Allowlist);
        assert_eq!(t.idx.tombstones.last().unwrap().what, Tombstone::All);
        let c = cx(&t.vault);
        off(&mut t.idx, &c).unwrap();
        assert_eq!(t.idx.machines["src"].role, Role::Off);
    }

    #[test]
    fn a_domain_the_source_lost_is_removed() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_mode(&mut t.idx, &c, Mode::Blocklist).unwrap();
        let mut r = request(
            vec![
                cookie("github.com", "a", "va"),
                cookie("gitlab.com", "b", "vb"),
            ],
            BOTH,
            0,
        );
        sync(&mut t, "src", &mut r);
        let mut r = request(vec![cookie("github.com", "a", "va")], BOTH, 0);
        sync(&mut t, "src", &mut r);
        assert!(!t.idx.domains.contains_key("gitlab.com"));
        assert!(t.vault.get(&entry_name("gitlab.com")).unwrap().is_none());
    }

    #[test]
    fn old_tombstones_raise_the_floor() {
        use mixtape_core::cookies::port::{STONE_AGE, STONE_COUNT, Stone};

        let mut idx = Index::default();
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
        assert_eq!(idx.tombstones.len(), 0);
        assert_eq!(idx.floor, 1005);
    }

    #[test]
    fn add_by_url_and_remove_cleans_rule_and_vault() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        // Pasted URL with scheme, uppercase host, port and path normalizes cleanly.
        keep(
            &mut t.idx,
            &c,
            " https://Linear.App:443/team/inbox?x=1 ",
            None,
        )
        .unwrap();
        assert_eq!(
            t.idx.policy.domain_status("linear.app", &c.hard),
            Status::Kept
        );
        // Push a cookie for it, then remove the site cleanly.
        let mut r = request(vec![cookie("linear.app", "sid", CANARY)], BOTH, 0);
        assert_eq!(sync(&mut t, "src", &mut r).accepted, 1);
        assert!(t.vault.get(&entry_name("linear.app")).unwrap().is_some());
        let c = cx(&t.vault);
        let ((), changed) = remove(&mut t.idx, &c, "https://linear.app/").unwrap();
        assert!(changed);
        assert_eq!(t.idx.policy.rules.len(), 0);
        assert!(!t.idx.domains.contains_key("linear.app"));
        assert!(t.vault.get(&entry_name("linear.app")).unwrap().is_none());
        assert_eq!(
            t.idx.tombstones.last().unwrap().what,
            Tombstone::Domain("linear.app".into())
        );
        // Removing again is a no-op.
        let ((), changed) = remove(&mut t.idx, &c, "linear.app").unwrap();
        assert!(!changed);
    }

    #[test]
    fn partial_push_keeps_other_domains_from_same_source() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "phone", Role::Source, Some(Browser::Safari)).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        keep(&mut t.idx, &c, "linear.app", None).unwrap();

        let mut r1 = request(vec![cookie("github.com", "a", "va")], BOTH, 0);
        r1.partial = true;
        assert_eq!(sync(&mut t, "phone", &mut r1).accepted, 1);

        let mut r2 = request(vec![cookie("linear.app", "b", "vb")], BOTH, 0);
        r2.partial = true;
        assert_eq!(sync(&mut t, "phone", &mut r2).accepted, 1);

        // Both domains remain sealed in the vault and present in seen.
        assert!(t.idx.domains.contains_key("github.com"));
        assert!(t.idx.domains.contains_key("linear.app"));
        assert!(t.idx.seen["github.com"].by.contains_key("phone"));
        assert!(t.idx.seen["linear.app"].by.contains_key("phone"));
    }

    #[test]
    fn keep_strips_leading_www_so_apex_cookies_match() {
        let mut t = setup();
        let c = cx(&t.vault);
        keep(&mut t.idx, &c, "https://www.example.com/account", None).unwrap();
        assert_eq!(
            t.idx.policy.domain_status("example.com", &c.hard),
            Status::Kept
        );
        assert_eq!(
            t.idx.policy.domain_status("www.example.com", &c.hard),
            Status::Kept
        );
        assert!(
            t.idx
                .policy
                .rules
                .iter()
                .any(|r| r.pattern == "example.com"),
            "stored pattern strips leading www."
        );
        // Bare two-label www.com stays intact (no parent domain behind it).
        keep(&mut t.idx, &c, "www.com", None).unwrap();
        assert!(t.idx.policy.rules.iter().any(|r| r.pattern == "www.com"));
        // Pre-existing exact www.* rules can still be removed by exact pattern.
        t.idx.set_rule("www.legacy.example", Verdict::Keep);
        let ((), changed) = remove(&mut t.idx, &c, "www.legacy.example").unwrap();
        assert!(changed);
        assert!(
            !t.idx
                .policy
                .rules
                .iter()
                .any(|r| r.pattern == "www.legacy.example")
        );
    }

    #[test]
    fn revoke_strips_leading_www_and_purges_apex_and_subdomains() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_mode(&mut t.idx, &c, Mode::Blocklist).unwrap();
        let mut r = request(
            vec![
                cookie("bank.com", "apex", "v1"),
                cookie("www.bank.com", "www", "v2"),
                cookie("secure.bank.com", "sec", "v3"),
                cookie("other.example", "ok", "v4"),
            ],
            BOTH,
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut r).accepted, 4);
        assert!(t.idx.domains.contains_key("bank.com"));
        assert!(t.idx.domains.contains_key("www.bank.com"));
        assert!(t.idx.domains.contains_key("secure.bank.com"));

        // Revoking a pasted www. URL blocks the apex domain and purges apex + subdomains.
        let c = cx(&t.vault);
        revoke(&mut t.idx, &c, "https://www.bank.com/login", None).unwrap();
        assert!(
            t.idx
                .policy
                .rules
                .iter()
                .any(|r| r.pattern == "bank.com" && r.verdict == Verdict::Revoke),
            "stored rule strips leading www."
        );
        for d in ["bank.com", "www.bank.com", "secure.bank.com"] {
            assert_eq!(
                t.idx.policy.domain_status(d, &c.hard),
                Status::Revoked,
                "{d} should be revoked"
            );
            assert!(!t.idx.domains.contains_key(d), "{d} should be purged");
            assert!(t.vault.get(&entry_name(d)).unwrap().is_none());
        }
        assert!(t.idx.domains.contains_key("other.example"));

        // Removing via a pasted www. URL falls back to removing the apex rule cleanly.
        let ((), changed) = remove(&mut t.idx, &c, "https://www.bank.com/settings").unwrap();
        assert!(changed);
        assert!(
            !t.idx
                .policy
                .rules
                .iter()
                .any(|r| r.pattern == "bank.com" || r.pattern == "www.bank.com")
        );

        // Bare two-label www.com stays intact (no parent domain behind it).
        revoke(&mut t.idx, &c, "www.com", None).unwrap();
        assert!(
            t.idx
                .policy
                .rules
                .iter()
                .any(|r| r.pattern == "www.com" && r.verdict == Verdict::Revoke)
        );

        // Revoking a site that had a legacy exact www.* keep rule cleans up that rule too.
        t.idx.set_rule("www.legacy.example", Verdict::Keep);
        revoke(&mut t.idx, &c, "www.legacy.example", None).unwrap();
        assert_eq!(
            t.idx.policy.domain_status("www.legacy.example", &c.hard),
            Status::Revoked
        );
        assert_eq!(
            t.idx.policy.domain_status("legacy.example", &c.hard),
            Status::Revoked
        );

        // Single-cookie revocation keeps the exact cookie domain unstripped.
        revoke(
            &mut t.idx,
            &c,
            "www.sub.example",
            Some(CookieTarget::new("sid", "/")),
        )
        .unwrap();
        assert!(
            t.idx
                .policy
                .revoked
                .iter()
                .any(|k| { k.domain == "www.sub.example" && k.name == "sid" && k.path == "/" })
        );
    }

    #[test]
    fn allowlist_drops_and_prunes_non_allowlisted_seen_domains() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();

        // Seed stale pre-existing non-allowlisted history in index.seen.
        t.idx.seen.insert(
            "private-bank.example".into(),
            Seen {
                by: BTreeMap::from([("src".into(), 4)]),
                first: 100,
                last: 200,
                reviewed: false,
            },
        );

        // Push contains both an allowlisted domain and an unkept domain in `seen`.
        let mut r = request(
            vec![
                cookie("github.com", "sid", CANARY),
                cookie("secret-site.example", "tok", "nope"),
            ],
            Consent {
                source: true,
                sink: false,
            },
            0,
        );
        let a = sync(&mut t, "src", &mut r);
        assert_eq!((a.accepted, a.dropped), (1, 1));
        assert!(t.idx.seen.contains_key("github.com"));
        assert!(
            !t.idx.seen.contains_key("secret-site.example"),
            "non-allowlisted domain in request must never be stored"
        );
        assert!(
            !t.idx.seen.contains_key("private-bank.example"),
            "pre-existing non-allowlisted domain must be pruned"
        );

        // Removing github.com from the allowlist prunes it from seen as well.
        let c = cx(&t.vault);
        remove(&mut t.idx, &c, "github.com").unwrap();
        assert!(!t.idx.seen.contains_key("github.com"));

        // Blocklist mode still records non-hard-blocked domains, and returning to Allowlist
        // immediately prunes every non-allowlisted seen entry.
        set_mode(&mut t.idx, &c, Mode::Blocklist).unwrap();
        let mut r = request(
            vec![
                cookie("github.com", "sid", CANARY),
                cookie("gitlab.com", "tok", "v2"),
            ],
            Consent {
                source: true,
                sink: false,
            },
            0,
        );
        sync(&mut t, "src", &mut r);
        assert!(t.idx.seen.contains_key("github.com"));
        assert!(t.idx.seen.contains_key("gitlab.com"));

        let c = cx(&t.vault);
        keep(&mut t.idx, &c, "github.com", None).unwrap();
        set_mode(&mut t.idx, &c, Mode::Allowlist).unwrap();
        assert!(t.idx.seen.contains_key("github.com"));
        assert!(
            !t.idx.seen.contains_key("gitlab.com"),
            "switching back to allowlist must prune non-allowlisted seen domains"
        );
    }

    #[test]
    fn hub_only_sink_tracks_status_without_local_sink_consent() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        set_role(&mut t.idx, &c, "dst", Role::Sink, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();

        // Source still strictly requires local consent.source = true.
        let mut unconsented_src = request(
            vec![cookie("github.com", "sid", CANARY)],
            Consent {
                source: false,
                sink: true,
            },
            0,
        );
        let a = sync(&mut t, "src", &mut unconsented_src);
        assert_eq!((a.accepted, a.dropped), (0, 1));
        assert!(t.idx.domains.is_empty());

        // Consented source succeeds.
        let mut consented_src = request(
            vec![cookie("github.com", "sid", CANARY)],
            Consent {
                source: true,
                sink: false,
            },
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut consented_src).accepted, 1);

        // Hub-assigned sink receives cookies and persists its SinkStatus with consent.sink = false.
        let mut sink_req = request(vec![], Consent::default(), 0);
        sink_req.cookies = None;
        sink_req.sink = Some(core::SinkStatus {
            browser: Browser::Chromium,
            open: true,
            injected_at: Some(1_000_000),
            cdp_port: Some(9223),
        });
        let a = sync(&mut t, "dst", &mut sink_req);
        assert_eq!(values(&a), [CANARY]);
        assert_eq!(t.idx.machines["dst"].sink, sink_req.sink);
    }

    #[test]
    fn legacy_allowlist_client_logging_out_of_last_kept_site_still_purges() {
        let mut t = setup();
        let c = cx(&t.vault);
        set_role(&mut t.idx, &c, "src", Role::Source, None).unwrap();
        keep(&mut t.idx, &c, "github.com", None).unwrap();

        let mut initial = request(
            vec![cookie("github.com", "sid", CANARY)],
            Consent {
                source: true,
                sink: false,
            },
            0,
        );
        assert_eq!(sync(&mut t, "src", &mut initial).accepted, 1);
        assert!(t.idx.domains.contains_key("github.com"));

        // Legacy un-upgraded client logs out of github.com (cookies empty), but still sends
        // a non-allowlisted domain in `req.seen`. After filtering through `may_observe`,
        // `seen_now` is empty, so github.com must still be purged from vault and seen.
        let mut logout = SyncRequest {
            protocol: 1,
            consent: Consent {
                source: true,
                sink: false,
            },
            browsers: vec!["firefox".into()],
            since: 0,
            seen: vec![core::SeenDomain {
                domain: "unkept.example".into(),
                cookies: 2,
            }],
            cookies: Some(Vec::new()),
            partial: false,
            sink: None,
            source: None,
        };
        let _ = sync(&mut t, "src", &mut logout);
        assert!(
            !t.idx.domains.contains_key("github.com"),
            "logging out of the last allowlisted site must purge it even when legacy req.seen is non-empty"
        );
        assert!(
            t.idx.seen.get("github.com").is_none_or(|s| s.by.is_empty()),
            "src must be cleared from github.com's seen map after logout"
        );
        assert!(!t.idx.seen.contains_key("unkept.example"));
    }

    #[test]
    fn cookie_hub_satisfies_cookie_store_port_contract() {
        let tmp = tempfile::tempdir().unwrap();
        let hub = CookieHub::open(tmp.path(), "https://hub.example.ts.net").unwrap();
        let port: &dyn CookieStore = &hub;

        assert_eq!(port.hub_host(), "hub.example.ts.net");
        assert_eq!(port.hard_block_hosts(), ["hub.example.ts.net"]);
        assert!(matches!(
            port.keep("hub.example.ts.net", None),
            Err(StoreError::Bad(_))
        ));

        port.set_role("src", Role::Source, Some(Browser::Chrome))
            .unwrap();
        port.keep("https://www.github.com/settings", None).unwrap();
        port.keep("gitlab.com", None).unwrap();

        // Push canary cookies through the hub's vault path, then operate exclusively
        // through `&dyn CookieStore` to verify metadata isolation and vault cleanup.
        let future = |domain: &str, name: &str, value: &str| {
            let mut c = cookie(domain, name, value);
            c.meta.expires = Some(4_000_000_000);
            c
        };
        let mut req = request(
            vec![
                future("github.com", "a", CANARY),
                future("github.com", "b", "val-b"),
                future("gitlab.com", "sid", "val-gl"),
            ],
            BOTH,
            0,
        );
        let pushed = hub
            .run_sync(|idx, cx| {
                let (p, persist) = push(idx, cx, "src", &mut req)?;
                Ok((p, persist, p.changed))
            })
            .unwrap();
        assert_eq!(pushed.accepted, 3);
        let vault_dir = tmp.path().join("cookies/vault");
        assert_eq!(std::fs::read_dir(&vault_dir).unwrap().count(), 2);

        // Index snapshot via the port never holds any cookie value.
        let idx = port.index().unwrap();
        assert!(!serde_json::to_string(&idx).unwrap().contains(CANARY));
        assert_eq!(idx.domains["github.com"].cookies.len(), 2);

        // Policy answer reflects enabled vs disabled.
        let ans_on = port.policy_answer("src", true).unwrap();
        assert!(ans_on.enabled && ans_on.role == Role::Source);
        let ans_off = port.policy_answer("src", false).unwrap();
        assert!(!ans_off.enabled && ans_off.role == Role::Off);

        // Single-cookie revoke rewrites the bundle; remove purges gitlab.com's bundle.
        port.revoke("github.com", Some(CookieTarget::new("a", "/")))
            .unwrap();
        assert_eq!(port.index().unwrap().domains["github.com"].cookies.len(), 1);
        assert!(port.remove("https://www.gitlab.com/").unwrap());
        assert!(!port.remove("gitlab.com").unwrap());
        assert_eq!(std::fs::read_dir(&vault_dir).unwrap().count(), 1);

        // Changes persist across reopening from disk.
        let reopened = CookieHub::open(tmp.path(), "https://hub.example.ts.net").unwrap();
        let port2: &dyn CookieStore = &reopened;
        assert_eq!(
            port2.index().unwrap().domains["github.com"].cookies.len(),
            1
        );
        assert!(!port2.index().unwrap().domains.contains_key("gitlab.com"));

        // Revoke all empties the vault and resets mode to Allowlist; off clears roles.
        port2.set_mode(Mode::Blocklist).unwrap();
        assert_eq!(port2.revoke_all().unwrap(), 1);
        assert_eq!(std::fs::read_dir(&vault_dir).unwrap().count(), 0);
        assert_eq!(port2.index().unwrap().policy.mode, Mode::Allowlist);
        port2.on().unwrap();
        port2.off().unwrap();
        assert_eq!(port2.index().unwrap().machines["src"].role, Role::Off);
    }
}
