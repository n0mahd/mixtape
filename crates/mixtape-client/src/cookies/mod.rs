//! Cookie sync on this machine (decision 0110): a source reads its browser's cookies and
//! sends the hub those the owner's policy keeps; a sink injects the hub's kept cookies
//! into its running Chromium browser through `DevTools`.
//!
//! Source capture requires two keys: this machine's own consent (`[cookies] source = true`
//! in `client.toml`, set by `mxtp cookies enable --source`) and the owner's role for it on
//! the hub. Receiving cookies as a sink is hub-controlled while Cookie Sync is enabled and
//! injects only into Mixtape's dedicated Chromium sink browser over UID-checked `DevTools`.
//! In Allowlist mode, a source skips reading/decrypting browser stores when the allowlist
//! is empty and never uploads non-allowlisted domains or counts; every source filters with
//! the hub's policy and hard blocks before anything is serialized, so a refused cookie's
//! value never leaves the machine. Values are held only in `Secret`s and buffers zeroed
//! when dropped; they are never printed, logged or written to disk here (`sink_state` keeps
//! keys only). `.expose()` is called in three files only: `chromium.rs` (decrypting),
//! `wire.rs` (the push) and `cdp.rs` (the injection); a test in `mixtape-gateway`
//! (`tests/expose_sites.rs`) counts them.
//!
//! - `sqlite`: a read-only SQLite + WAL reader. `discover`: browsers and profiles.
//! - `firefox`, `chromium` (+ `keyring`): reading each family's store.
//! - `wire`: the sync JSON. `ws` + `cdp`: `DevTools` over a WebSocket on 127.0.0.1;
//!   `owner`: that the port's listener is this user's before anything is sent to it.
//! - `sink_state`: what a sink injected. `doctor`, `cli`: `mxtp cookies …`.
//!
//! [`tick`] is one sync: `mxtp daemon` runs one every [`TICK`] on its own thread
//! ([`serve`]), keeping derived keyring keys and what it last sent in memory; a timer's
//! `mxtp run` runs one after its pass ([`once`]).

pub mod cdp;
pub mod chromium;
pub mod cli;
pub mod discover;
pub mod doctor;
pub mod firefox;
pub mod keyring;
pub mod launch;
pub mod owner;
pub mod sink_state;
pub mod sqlite;
pub mod wire;
pub mod ws;

use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;
use std::time::{Duration, SystemTime};

use mixtape_core::cookies::{
    Browser, BrowserFamily, CookieKey, CookieMeta, KeyringIssue, PolicyAnswer, SeenDomain,
    SinkStatus, SourceStatus, Tombstone, Verdict,
};
use mixtape_keystore::Secret;
use sha2::{Digest as _, Sha256};

use crate::config::{Config, CookiesConfig, Paths};
use discover::{Os, Profile};
use sink_state::{InjectedCookie, SinkState};
use wire::{InCookie, SyncAnswer, SyncRequest};

/// How often `mxtp daemon` syncs cookies.
pub const TICK: Duration = Duration::from_secs(30);

/// One cookie read from a browser: its metadata and its value. The value's length and a
/// salted digest are taken as it is read, so nothing needs to look at it again but the
/// push.
#[allow(missing_debug_implementations, reason = "holds a cookie value")]
pub struct Cookie {
    pub meta: CookieMeta,
    pub value: Secret<String>,
    /// The value's length in bytes.
    pub len: usize,
    /// SHA-256 of this process's salt and the value: whether it changed, in memory only.
    digest: [u8; 32],
}

/// This process's salt for value digests, so a digest means nothing outside it.
fn salt() -> &'static [u8; 16] {
    static SALT: std::sync::OnceLock<[u8; 16]> = std::sync::OnceLock::new();
    SALT.get_or_init(|| *uuid::Uuid::new_v4().as_bytes())
}

impl Cookie {
    /// A cookie from its metadata and its value's bytes, or None when they aren't UTF-8.
    #[must_use]
    pub fn new(meta: CookieMeta, bytes: &[u8]) -> Option<Self> {
        let text = std::str::from_utf8(bytes).ok()?;
        let mut h = Sha256::new();
        h.update(salt());
        h.update(bytes);
        Some(Self {
            meta,
            len: bytes.len(),
            digest: h.finalize().into(),
            value: Secret::new(text.to_owned()),
        })
    }
}

/// What reading one cookie store gave.
#[derive(Default)]
#[allow(missing_debug_implementations, reason = "holds cookie values")]
pub struct Harvest {
    pub cookies: Vec<Cookie>,
    /// Rows left out: partitioned, a container's, an IP host, not UTF-8.
    pub skipped: usize,
    /// Values no key here decrypts.
    pub undecryptable: usize,
    /// Why a Chromium keyring lookup failed during this read, if any.
    pub keyring_issue: Option<KeyringIssue>,
    /// Chromium's `meta.version`; Firefox's `user_version`.
    pub schema: i64,
    /// How many values of each kind it holds.
    pub kinds: BTreeMap<chromium::Kind, usize>,
}

/// Reads one profile's cookie store.
///
/// # Errors
/// The store can't be read.
pub fn read_profile(profile: &Profile, keys: &mut chromium::Keys) -> Result<Harvest, String> {
    read_profile_matching(profile, keys, |_| true)
}

/// Reads cookies from one profile's store whose normalized domain satisfies `allow_domain`,
/// skipping non-matching rows before decryption.
///
/// # Errors
/// The store can't be read.
pub fn read_profile_matching(
    profile: &Profile,
    keys: &mut chromium::Keys,
    allow_domain: impl Fn(&str) -> bool,
) -> Result<Harvest, String> {
    match profile.browser.family() {
        BrowserFamily::Firefox => firefox::read_matching(&profile.db, allow_domain),
        BrowserFamily::Chromium => chromium::read_matching(&profile.db, keys, allow_domain),
        BrowserFamily::Safari => Err("Safari syncs from the Mixtape Safari Web Extension".into()),
    }
}

/// A file's size and time, to tell whether a store changed since it was last read.
type Stamp = (PathBuf, Option<(u64, Option<SystemTime>)>);

fn stamps(profiles: &[Profile]) -> Vec<Stamp> {
    profiles
        .iter()
        .flat_map(|p| [p.db.clone(), sqlite::wal_path(&p.db)])
        .map(|f| {
            let m = std::fs::metadata(&f)
                .ok()
                .map(|m| (m.len(), m.modified().ok()));
            (f, m)
        })
        .collect()
}

/// What cookie sync keeps between ticks, in memory only: the keyring's derived keys, the
/// policy last heard, and what the last push sent (by domain, a salted digest).
pub struct Engine {
    os: Os,
    keys: BTreeMap<Browser, chromium::Keys>,
    policy: Option<PolicyAnswer>,
    stamps: Vec<Stamp>,
    sent: BTreeMap<String, [u8; 32]>,
    sent_policy: Option<u64>,
    pushed_once: bool,
    source_status: Option<SourceStatus>,
}

impl std::fmt::Debug for Engine {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.debug_struct("Engine")
            .field("os", &self.os)
            .field("domains_sent", &self.sent.len())
            .field("pushed_once", &self.pushed_once)
            .finish_non_exhaustive()
    }
}

impl Default for Engine {
    fn default() -> Self {
        Self::new(Os::here())
    }
}

impl Engine {
    #[must_use]
    pub fn new(os: Os) -> Self {
        Self {
            os,
            keys: BTreeMap::new(),
            policy: None,
            stamps: Vec::new(),
            sent: BTreeMap::new(),
            sent_policy: None,
            pushed_once: false,
            source_status: None,
        }
    }

    fn keys_for(&mut self, browser: Browser) -> &mut chromium::Keys {
        let os = self.os;
        self.keys
            .entry(browser)
            .or_insert_with(|| chromium::Keys::new(browser, os))
    }
}

/// What one tick did, in words. Never a value.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Ticked {
    pub lines: Vec<String>,
    pub problems: Vec<String>,
}

/// A source's push, ready to send.
struct Prepared {
    cookies: Vec<Cookie>,
    seen: Vec<SeenDomain>,
    digests: BTreeMap<String, [u8; 32]>,
    stamps: Vec<Stamp>,
    policy: u64,
    domains: usize,
}

/// The hub's own session cookie: never captured or injected, whatever the hub says.
pub const HUB_COOKIE: &str = "__Host-mixtape";

/// The hub's host, from its origin (`https://hub.example.ts.net:7443`).
pub(crate) fn hub_host(hub: &str) -> Option<String> {
    let url = reqwest::Url::parse(hub).ok()?;
    let host = url
        .host_str()?
        .trim_start_matches('[')
        .trim_end_matches(']')
        .to_ascii_lowercase();
    (!host.is_empty()).then_some(host)
}

/// The hard blocks: the hub's, and always this machine's own idea of them (the hub's host
/// and session cookie), so a hub that leaves its own out still never gets them.
fn hard_lists(p: &PolicyAnswer, hub: &str) -> (Vec<String>, Vec<String>) {
    let mut hosts = p.hard_block_hosts.clone();
    hosts.extend(hub_host(hub));
    let mut names = p.hard_block_names.clone();
    names.push(HUB_COOKIE.to_owned());
    hosts.sort();
    hosts.dedup();
    names.sort();
    names.dedup();
    (hosts, names)
}

fn strs(v: &[String]) -> Vec<&str> {
    v.iter().map(String::as_str).collect()
}

fn hard_blocked_host(domain: &str, hosts: &[&str]) -> bool {
    hosts
        .iter()
        .any(|h| mixtape_core::cookies::rule_matches(h, domain))
}

/// Reads matching cookies from `profiles`, recording safe source status on `engine`.
fn harvest_profiles(
    profiles: &[Profile],
    engine: &mut Engine,
    policy: &mixtape_core::cookies::Policy,
    hosts: &[&str],
    now: i64,
) -> Result<BTreeMap<(CookieKey, bool), Cookie>, String> {
    let mut all: BTreeMap<(CookieKey, bool), Cookie> = BTreeMap::new();
    let mut undecryptable: usize = 0;
    let mut keyring_issue: Option<KeyringIssue> = None;
    for p in profiles {
        let keys = engine.keys_for(p.browser);
        keys.clear_missing();
        let harvest = read_profile_matching(p, keys, |d| policy.may_observe(d, hosts))
            .map_err(|e| format!("{}: {e}", p.spec()))?;
        undecryptable = undecryptable.saturating_add(harvest.undecryptable);
        if keyring_issue.is_none() {
            keyring_issue = harvest.keyring_issue;
        }
        for c in harvest.cookies {
            all.entry((c.meta.key.clone(), c.meta.host_only))
                .or_insert(c);
        }
    }
    engine.source_status = Some(SourceStatus {
        no_browsers: false,
        undecryptable: u32::try_from(undecryptable).unwrap_or(u32::MAX),
        keyring_issue,
        read_at: Some(now),
    });
    Ok(all)
}

/// Reads the source's profiles and filters them with `policy`, or None when nothing
/// changed since the last push (the stores and the policy both stood still) or when the
/// policy is an empty allowlist (in which case no browser DB is opened or decrypted).
fn prepare(
    home: &std::path::Path,
    hub: &str,
    local: &CookiesConfig,
    engine: &mut Engine,
    policy: &PolicyAnswer,
    now: i64,
) -> Result<Option<Prepared>, String> {
    if !policy.policy.may_keep_any() {
        engine.sent.clear();
        engine.stamps.clear();
        engine.sent_policy = Some(policy.policy.version);
        engine.pushed_once = true;
        engine.source_status = None;
        return Ok(None);
    }
    let profiles = discover::select(home, engine.os, &local.browsers, policy.browser)?;
    if profiles.is_empty() {
        engine.source_status = Some(SourceStatus {
            no_browsers: true,
            undecryptable: 0,
            keyring_issue: None,
            read_at: Some(now),
        });
        return Err("no browser with a cookie store was found on this machine".to_owned());
    }
    let now_stamps = stamps(&profiles);
    if engine.pushed_once
        && engine.sent_policy == Some(policy.policy.version)
        && engine.stamps == now_stamps
    {
        return Ok(None);
    }
    let (hosts, names) = hard_lists(policy, hub);
    let (hosts, names) = (strs(&hosts), strs(&names));
    let all = harvest_profiles(&profiles, engine, &policy.policy, &hosts, now)?;
    let mut seen: BTreeMap<String, u32> = BTreeMap::new();
    let mut kept: BTreeMap<String, Vec<Cookie>> = BTreeMap::new();
    for (_, c) in all {
        let domain = &c.meta.key.domain;
        if !policy.policy.may_observe(domain, &hosts)
            || mixtape_core::cookies::expired(&c.meta, now)
        {
            continue;
        }
        *seen.entry(domain.clone()).or_default() += 1;
        // Refused here, so its value never leaves the machine.
        let keep = policy.policy.decides(&c.meta.key, &hosts, &names) == Verdict::Keep
            && c.meta.validate(c.len).is_ok();
        if keep {
            kept.entry(domain.clone()).or_default().push(c);
        }
    }
    let digests: BTreeMap<String, [u8; 32]> = kept
        .iter()
        .map(|(d, cs)| {
            let mut h = Sha256::new();
            for c in cs {
                h.update(serde_json::to_vec(&c.meta).unwrap_or_default());
                h.update(c.digest);
            }
            (d.clone(), h.finalize().into())
        })
        .collect();
    let cold = !engine.pushed_once || engine.sent_policy != Some(policy.policy.version);
    // A domain sent before whose kept cookies are all gone: left out of `seen` this once,
    // so the hub removes what it holds of it.
    let emptied: BTreeSet<&String> = engine
        .sent
        .keys()
        .filter(|d| !digests.contains_key(*d))
        .collect();
    let mut cookies = Vec::new();
    let mut domains = 0;
    for (d, cs) in kept {
        if cold || engine.sent.get(&d) != digests.get(&d) {
            domains += 1;
            cookies.extend(cs);
        }
    }
    let seen = seen
        .into_iter()
        .filter(|(d, _)| !emptied.contains(d))
        .map(|(domain, cookies)| SeenDomain { domain, cookies })
        .collect();
    Ok(Some(Prepared {
        cookies,
        seen,
        digests,
        stamps: now_stamps,
        policy: policy.policy.version,
        domains,
    }))
}

/// Which browser a sink injects into, for the hub's page.
fn sink_browser(
    local: &CookiesConfig,
    said: Option<&str>,
    home: &std::path::Path,
    os: Os,
) -> Browser {
    said.and_then(cdp::browser_of)
        .or_else(|| {
            local.browsers.iter().find_map(|s| {
                Browser::from_slug(s.split(':').next().unwrap_or_default())
                    .filter(|b| b.family() == BrowserFamily::Chromium)
            })
        })
        .or_else(|| {
            discover::installed(home, os)
                .into_iter()
                .find(|b| b.family() == BrowserFamily::Chromium)
        })
        .unwrap_or(Browser::Chrome)
}

/// Now, in Unix seconds.
fn now() -> i64 {
    i64::try_from(crate::release::now_secs()).unwrap_or(i64::MAX)
}

/// The sync request: this machine's consent and browsers, a source's push, and a sink's
/// state (whether its browser answers on the CDP port now).
#[allow(clippy::too_many_arguments, reason = "internal wire request builder")]
fn request<'a>(
    home: &std::path::Path,
    local: &CookiesConfig,
    os: Os,
    sink: &SinkState,
    sinking: bool,
    since: u64,
    cdp_browser: Option<&str>,
    prepared: Option<&'a Prepared>,
    source_status: Option<SourceStatus>,
) -> SyncRequest<'a> {
    let status = (sinking || local.sink).then(|| SinkStatus {
        browser: sink_browser(local, cdp_browser, home, os),
        open: cdp_browser.is_some(),
        injected_at: sink.injected_at,
        cdp_port: Some(local.cdp_port),
    });
    SyncRequest {
        protocol: mixtape_core::cookies::PROTOCOL,
        consent: local.consent(),
        browsers: discover::installed(home, os)
            .into_iter()
            .map(|b| b.slug().to_owned())
            .collect(),
        since,
        seen: prepared.map_or_default(|p| p.seen.clone()),
        cookies: prepared.map(|p| p.cookies.as_slice()),
        sink: status,
        source: local.source.then_some(source_status).flatten(),
    }
}

fn is_bound_cookie(domain: &str, name: &str, bound_hint: bool) -> bool {
    bound_hint || mixtape_core::cookies::may_be_device_bound(domain, name)
}

/// Returns `true` if any non-expired, non-device-bound cookie previously verified as
/// injected is absent from Chrome's live cookie jar.
fn has_live_jar_drift(sink: &SinkState, live: &BTreeSet<(CookieKey, bool)>, now: i64) -> bool {
    sink.injected.iter().any(|c| {
        c.expires.is_none_or(|e| e > now)
            && !is_bound_cookie(&c.key.domain, &c.key.name, c.bound_hint)
            && !live.contains(&(c.key.clone(), c.host_only))
    })
}

/// Computes the `since` generation to send to the hub: `0` forces a full snapshot when
/// reconciliation (`--force`, fresh launch, or live-jar drift) is needed, or when the
/// machine is neither sinking nor holding previously injected cookies.
const fn compute_since(
    sinking: bool,
    has_injected: bool,
    reconcile: bool,
    applied_gen: u64,
) -> u64 {
    if (sinking && reconcile) || !(sinking || has_injected) {
        0
    } else {
        applied_gen
    }
}

/// Connects to Chromium's CDP port once for this tick and checks whether any previously
/// verified cookie disappeared from the live jar.
fn probe_sink_cdp(
    local: &CookiesConfig,
    sink: &SinkState,
    hub_sinking: bool,
    has_injected: bool,
    force_full: bool,
    now: i64,
) -> (Option<cdp::Cdp>, bool) {
    let mut cdp_conn = if hub_sinking || has_injected || local.sink {
        cdp::Cdp::connect(local.cdp_port).ok()
    } else {
        None
    };
    let drift = if hub_sinking && !force_full && sink.applied_gen > 0 && !sink.injected.is_empty() {
        if let Some(ref mut cdp) = cdp_conn {
            if let Ok(live) = cdp.get_cookie_keys() {
                has_live_jar_drift(sink, &live, now)
            } else {
                cdp_conn = None;
                false
            }
        } else {
            false
        }
    } else {
        false
    };
    (cdp_conn, drift)
}

/// One sync with the hub: a source's push (when both keys allow capture and its store or
/// the policy changed) and a sink's pull and injection (whenever Cookie Sync is enabled
/// and this machine's hub role includes Sink, or when previously injected cookies must be
/// removed). Never fails outright: what went wrong is in [`Ticked::problems`].
pub fn tick(paths: &Paths, config: &Config, engine: &mut Engine) -> Ticked {
    tick_inner(paths, config, engine, false, false)
}

/// Like [`tick`], but reports hub-unreachable errors even when this machine has no local
/// cookie consent or cached sink role yet (used by explicit `mxtp cookies sync`).
pub fn tick_explicit(paths: &Paths, config: &Config, engine: &mut Engine) -> Ticked {
    tick_inner(paths, config, engine, true, false)
}

/// Like [`tick`], forcing a full reconciliation (`since = 0`) against the hub without
/// clearing `cookies.json` before injection succeeds. Used by `mxtp cookies sync --force`
/// (`report_when_idle = true`) and fresh `mxtp cookies launch` (`report_when_idle = false`).
pub fn tick_force(
    paths: &Paths,
    config: &Config,
    engine: &mut Engine,
    report_when_idle: bool,
) -> Ticked {
    tick_inner(paths, config, engine, report_when_idle, true)
}

fn refresh_policy(
    config: &Config,
    engine: &mut Engine,
    report_when_idle: bool,
    has_injected: bool,
    t: &mut Ticked,
) -> bool {
    let known = engine.policy.as_ref().map(|p| p.policy.version);
    match crate::http::cookie_policy(&config.hub, &config.token, known) {
        Ok(Some(p)) => {
            engine.policy = Some(p);
            true
        }
        Ok(None) => true,
        Err(e) => {
            let interested = report_when_idle
                || config.cookies.active()
                || has_injected
                || engine
                    .policy
                    .as_ref()
                    .is_some_and(|p| p.enabled && p.role.sinks());
            if interested {
                t.problems
                    .push(format!("cookie sync couldn't reach the hub: {e}"));
            }
            false
        }
    }
}

fn record_push(prepared: Prepared, answer: &SyncAnswer, engine: &mut Engine, t: &mut Ticked) {
    let n = prepared.cookies.len();
    if n > 0 || prepared.domains > 0 {
        t.lines.push(format!(
            "Cookies: sent {n} for {} site{} (the hub kept {}, dropped {}).",
            prepared.domains,
            if prepared.domains == 1 { "" } else { "s" },
            answer.accepted,
            answer.dropped
        ));
    }
    engine.sent = prepared.digests;
    engine.stamps = prepared.stamps;
    engine.sent_policy = Some(prepared.policy);
    engine.pushed_once = true;
}

fn tick_inner(
    paths: &Paths,
    config: &Config,
    engine: &mut Engine,
    report_when_idle: bool,
    force_full: bool,
) -> Ticked {
    let local = &config.cookies;
    let mut t = Ticked::default();
    let now = now();
    let state_path = sink_state::path(paths);
    let mut sink = SinkState::load(&state_path);
    let has_injected = !sink.injected.is_empty() || sink.applied_gen > 0;

    if !refresh_policy(config, engine, report_when_idle, has_injected, &mut t) {
        return t;
    }

    let hub_sinking = engine
        .policy
        .as_ref()
        .is_some_and(|p| p.enabled && p.role.sinks());
    // Source capture strictly requires two keys: local consent AND hub role.
    let capture = local.source
        && engine
            .policy
            .as_ref()
            .is_some_and(|p| p.enabled && p.role.sources());

    if !local.active() && !hub_sinking && !has_injected {
        return t;
    }

    let mut prepared = None;
    if capture && let Some(policy) = engine.policy.clone() {
        match prepare(&paths.home, &config.hub, local, engine, &policy, now) {
            Ok(p) => {
                if let Some(st) = engine.source_status
                    && st.undecryptable > 0
                    && let Some(issue) = st.keyring_issue
                {
                    t.problems.push(format!(
                        "{} cookies couldn't be decrypted: {}",
                        st.undecryptable,
                        keyring::hint(issue)
                    ));
                }
                prepared = p;
            }
            Err(e) => t.problems.push(format!("cookies weren't read: {e}")),
        }
    }

    let (cdp_conn, drift) =
        probe_sink_cdp(local, &sink, hub_sinking, has_injected, force_full, now);
    let since = compute_since(
        hub_sinking,
        has_injected,
        force_full || drift,
        sink.applied_gen,
    );

    let req = request(
        &paths.home,
        local,
        engine.os,
        &sink,
        hub_sinking,
        since,
        cdp_conn.as_ref().map(|c| c.browser.as_str()),
        prepared.as_ref(),
        engine.source_status,
    );
    let Some(body) = req.to_json() else {
        t.problems
            .push("the cookie sync request couldn't be written".to_owned());
        return t;
    };
    drop(req);
    let answer = match crate::http::cookie_sync(&config.hub, &config.token, body)
        .and_then(|bytes| SyncAnswer::from_json(&bytes))
    {
        Ok(a) => a,
        Err(e) => {
            t.problems
                .push(format!("cookie sync couldn't reach the hub: {e}"));
            return t;
        }
    };
    if let Some(p) = prepared {
        record_push(p, &answer, engine, &mut t);
    }
    if engine.policy.as_ref().map(|p| p.policy.version) != Some(answer.policy.policy.version) {
        // The policy moved: the next tick reads and sends afresh.
        engine.pushed_once = false;
    }
    engine.policy = Some(answer.policy.clone());
    if (answer.enabled && answer.role.sinks()) || has_injected {
        apply(
            config,
            &answer,
            &mut sink,
            &state_path,
            now,
            cdp_conn,
            &mut t,
        );
    }
    t
}

/// What a sink must do with an answer: the cookies to remove (key, host-only), those to
/// set, the candidate injected set after, and the generation to remember.
struct Plan<'a> {
    delete: Vec<(CookieKey, bool)>,
    set: Vec<&'a InCookie>,
    injected: BTreeMap<(CookieKey, bool), InjectedCookie>,
    generation: u64,
}

/// Works out an answer in the protocol's order: with `full` everything injected goes;
/// then each tombstone; then each listed domain's cookies replace what was injected there.
fn plan<'a>(answer: &'a SyncAnswer, sink: &SinkState, hub: &str) -> Plan<'a> {
    let mut injected: BTreeMap<(CookieKey, bool), InjectedCookie> = sink
        .injected
        .iter()
        .map(|c| ((c.key.clone(), c.host_only), c.clone()))
        .collect();
    let mut delete: BTreeSet<(CookieKey, bool)> = BTreeSet::new();
    let mut take = |injected: &mut BTreeMap<(CookieKey, bool), InjectedCookie>,
                    pick: &dyn Fn(&CookieKey) -> bool| {
        let gone: Vec<(CookieKey, bool)> =
            injected.keys().filter(|(k, _)| pick(k)).cloned().collect();
        for g in gone {
            injected.remove(&g);
            delete.insert(g);
        }
    };
    if answer.full {
        take(&mut injected, &|_| true);
    }
    for t in &answer.delete {
        match t {
            Tombstone::All => take(&mut injected, &|_| true),
            Tombstone::Domain(d) => take(&mut injected, &|k| k.domain == *d),
            Tombstone::Cookie(c) => take(&mut injected, &|k| k == c),
        }
    }
    let (hosts, names) = hard_lists(&answer.policy, hub);
    let hosts = strs(&hosts);
    let mut set: Vec<&InCookie> = Vec::new();
    for d in &answer.domains {
        let incoming: Vec<&InCookie> = answer
            .cookies
            .iter()
            .filter(|c| c.meta.key.domain == *d)
            .filter(|c| {
                c.meta.validate(c.value.len).is_ok()
                    && !hard_blocked_host(d, &hosts)
                    && !names
                        .iter()
                        .any(|n| n.eq_ignore_ascii_case(&c.meta.key.name))
            })
            .collect();
        let now_here: Vec<((CookieKey, bool), InjectedCookie)> = incoming
            .iter()
            .map(|c| {
                let id = (c.meta.key.clone(), c.meta.host_only);
                let rec = InjectedCookie {
                    key: c.meta.key.clone(),
                    host_only: c.meta.host_only,
                    expires: c.meta.expires,
                    bound_hint: is_bound_cookie(
                        &c.meta.key.domain,
                        &c.meta.key.name,
                        c.meta.bound_hint,
                    ),
                };
                (id, rec)
            })
            .collect();
        take(&mut injected, &|k| k.domain == *d);
        injected.extend(now_here);
        set.extend(incoming);
    }
    // A cookie set again needn't be removed first: setting it replaces it.
    for c in &set {
        delete.remove(&(c.meta.key.clone(), c.meta.host_only));
    }
    let sinking = answer.enabled && answer.role.sinks();
    Plan {
        delete: delete.into_iter().collect(),
        set,
        injected,
        // Not a sink now: start from nothing when it becomes one again.
        generation: if sinking { answer.generation } else { 0 },
    }
}

/// Result of verifying planned injections against Chrome's live cookie jar.
struct VerifiedApply {
    /// Cookies to persist in `cookies.json`: strictly those confirmed present in Chrome.
    injected: Vec<InjectedCookie>,
    /// How many cookies from `plan.set` landed in Chrome (present and not rejected).
    landed: usize,
    /// Non-expired, non-device-bound cookies from `plan.set` that failed to land.
    missing: Vec<CookieKey>,
}

fn verify_injection(
    planned: BTreeMap<(CookieKey, bool), InjectedCookie>,
    set: &[&InCookie],
    rejected: &[cdp::RejectedCookie],
    live: &BTreeSet<(CookieKey, bool)>,
    now: i64,
) -> VerifiedApply {
    let rejected_keys: BTreeSet<(CookieKey, bool)> = rejected
        .iter()
        .map(|r| (r.key.clone(), r.host_only))
        .collect();
    let injected: Vec<InjectedCookie> = planned
        .into_iter()
        .filter(|(k, _)| live.contains(k))
        .map(|(_, c)| c)
        .collect();
    let mut landed = 0usize;
    let mut missing = Vec::new();
    for c in set {
        let key = (c.meta.key.clone(), c.meta.host_only);
        let present = live.contains(&key) && !rejected_keys.contains(&key);
        if present {
            landed += 1;
        } else if !mixtape_core::cookies::expired(&c.meta, now)
            && !is_bound_cookie(&c.meta.key.domain, &c.meta.key.name, c.meta.bound_hint)
        {
            missing.push(c.meta.key.clone());
        }
    }
    VerifiedApply {
        injected,
        landed,
        missing,
    }
}

/// Applies an answer as a sink: through CDP when there is anything to change, verifies
/// injected cookies against Chrome's live jar, and keeps only verified keys in state.
fn apply(
    config: &Config,
    answer: &SyncAnswer,
    sink: &mut SinkState,
    state_path: &std::path::Path,
    now: i64,
    cdp_conn: Option<cdp::Cdp>,
    t: &mut Ticked,
) {
    let local = &config.cookies;
    let p = plan(answer, sink, &config.hub);
    if p.delete.is_empty() && p.set.is_empty() {
        if sink.applied_gen != p.generation {
            sink.applied_gen = p.generation;
            if let Err(e) = sink.save(state_path) {
                t.problems.push(e);
            }
        }
        return;
    }
    let mut cdp = match cdp_conn {
        Some(c) => c,
        None => match cdp::Cdp::connect(local.cdp_port) {
            Ok(c) => c,
            Err(e) => {
                t.problems.push(format!(
                    "cookies weren't injected: {e}. Run `mxtp cookies launch` (or start Chromium with --remote-debugging-port={})",
                    local.cdp_port
                ));
                return;
            }
        },
    };
    if let Err(e) = cdp.delete_cookies(&p.delete) {
        t.problems.push(format!("cookies weren't injected: {e}"));
        return;
    }
    let rejected = match cdp.set_cookies(&p.set) {
        Ok(r) => r,
        Err(e) => {
            t.problems.push(format!("cookies weren't injected: {e}"));
            return;
        }
    };
    let verified = if p.injected.is_empty() && p.set.is_empty() {
        VerifiedApply {
            injected: Vec::new(),
            landed: 0,
            missing: Vec::new(),
        }
    } else {
        let live = match cdp.get_cookie_keys() {
            Ok(l) => l,
            Err(e) => {
                t.problems
                    .push(format!("cookies couldn't be verified in the browser: {e}"));
                return;
            }
        };
        verify_injection(p.injected, &p.set, &rejected, &live, now)
    };
    sink.injected = verified.injected;
    sink.applied_gen = p.generation;
    sink.injected_at = Some(now);
    if let Err(e) = sink.save(state_path) {
        t.problems.push(e);
    }
    t.lines.push(format!(
        "Cookies: injected {} into {}, removed {}.",
        verified.landed,
        cdp.browser,
        p.delete.len()
    ));
    if !verified.missing.is_empty() {
        let sample: Vec<String> = verified
            .missing
            .iter()
            .take(5)
            .map(|k| format!("{}/{}", k.domain, k.name))
            .collect();
        let more = verified.missing.len().saturating_sub(sample.len());
        let suffix = if more > 0 {
            format!(", and {more} more")
        } else {
            String::new()
        };
        t.problems.push(format!(
            "{} cookie{} didn't land in {} ({}{suffix})",
            verified.missing.len(),
            if verified.missing.len() == 1 { "" } else { "s" },
            cdp.browser,
            sample.join(", "),
        ));
    }
}

/// Removes every cookie this machine injected, through CDP, and forgets them.
///
/// # Errors
/// The browser isn't reachable (they stay recorded, to remove later).
pub fn remove_injected(paths: &Paths, port: u16) -> Result<usize, String> {
    let path = sink_state::path(paths);
    let mut sink = SinkState::load(&path);
    if sink.injected.is_empty() {
        return Ok(0);
    }
    let keys: Vec<(CookieKey, bool)> = sink
        .injected
        .iter()
        .map(|c| (c.key.clone(), c.host_only))
        .collect();
    let mut cdp = cdp::Cdp::connect(port).map_err(|e| e.to_string())?;
    cdp.delete_cookies(&keys).map_err(|e| e.to_string())?;
    sink.injected.clear();
    sink.applied_gen = 0;
    sink.save(&path)?;
    Ok(keys.len())
}

/// Probes this machine's discovered source browser stores once, warming up the OS
/// keyring (and triggering any macOS Keychain access prompt interactively) and returning
/// a safe [`SourceStatus`] summary.
#[must_use]
pub fn probe_source(paths: &Paths, local: &CookiesConfig, os: Os) -> SourceStatus {
    let now = now();
    let profiles = discover::select(&paths.home, os, &local.browsers, None)
        .unwrap_or_else(|_| discover::all(&paths.home, os));
    if profiles.is_empty() {
        return SourceStatus {
            no_browsers: true,
            undecryptable: 0,
            keyring_issue: None,
            read_at: Some(now),
        };
    }
    let mut engine = Engine::new(os);
    let mut undecryptable: usize = 0;
    let mut keyring_issue: Option<KeyringIssue> = None;
    for p in &profiles {
        let keys = engine.keys_for(p.browser);
        if let Ok(h) = read_profile(p, keys) {
            undecryptable = undecryptable.saturating_add(h.undecryptable);
            if keyring_issue.is_none() {
                keyring_issue = h.keyring_issue;
            }
        }
    }
    SourceStatus {
        no_browsers: false,
        undecryptable: u32::try_from(undecryptable).unwrap_or(u32::MAX),
        keyring_issue,
        read_at: Some(now),
    }
}

/// Tells the hub this machine's consent and current browser readiness (after
/// `mxtp cookies enable` or `disable`), with nothing pushed and nothing asked for.
/// Best effort.
pub fn report_consent(paths: &Paths, config: &Config, source_status: Option<SourceStatus>) {
    let os = Os::here();
    let local = &config.cookies;
    let sink = SinkState::load(&sink_state::path(paths));
    let has_injected = !sink.injected.is_empty() || sink.applied_gen > 0;
    let cdp_version = local
        .sink
        .then(|| cdp::version(local.cdp_port).ok())
        .flatten();
    let since = compute_since(local.sink, has_injected, false, sink.applied_gen);
    let req = request(
        &paths.home,
        local,
        os,
        &sink,
        local.sink,
        since,
        cdp_version.as_ref().map(|v| v.browser.as_str()),
        None,
        source_status,
    );
    if let Some(body) = req.to_json() {
        let _ = crate::http::cookie_sync(&config.hub, &config.token, body);
    }
}

/// One tick after a timer's pass: what it did printed, its problems printed only when
/// they change (`cookies-said.json`, as the pass's own). Checks the hub's cookie policy
/// so hub-assigned sinks pull without needing local sink consent; stays quiet when off.
pub fn once(paths: &Paths) {
    let Ok(config) = Config::load(&paths.config) else {
        return;
    };
    let t = tick(paths, &config, &mut Engine::default());
    for l in &t.lines {
        println!("{l}");
    }
    let file = paths.state.with_file_name("cookies-said.json");
    match crate::pass::said_in(paths, &file, &t.problems, false) {
        crate::pass::Said::Unchanged => {}
        crate::pass::Said::Cleared => println!("Cookie sync problems cleared."),
        crate::pass::Said::Changed => {
            for p in &t.problems {
                eprintln!("problem: {p}");
            }
        }
    }
}

/// `mxtp daemon`'s cookie thread: a tick every [`TICK`], with keyring keys, cached
/// policy version and what it sent kept in memory between ticks. A problem is printed once,
/// until it changes.
pub fn serve(paths: &Paths) -> ! {
    let mut engine = Engine::default();
    let mut said: Vec<String> = Vec::new();
    loop {
        if let Ok(config) = Config::load(&paths.config) {
            let t = tick(paths, &config, &mut engine);
            for l in &t.lines {
                println!("{l}");
            }
            if t.problems != said {
                for p in &t.problems {
                    eprintln!("problem: {p}");
                }
                if t.problems.is_empty() && !said.is_empty() {
                    println!("Cookie sync problems cleared.");
                }
                said = t.problems;
            }
        }
        std::thread::sleep(TICK);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::cookies::{Policy, Role, SameSite};

    const HUB: &str = "https://hub.example.ts.net:7443";

    #[allow(clippy::needless_pass_by_value, reason = "built inline by each case")]
    fn answer(json: serde_json::Value) -> SyncAnswer {
        SyncAnswer::from_json(json.to_string().as_bytes()).unwrap()
    }

    fn policy() -> serde_json::Value {
        serde_json::to_value(PolicyAnswer {
            protocol: 1,
            enabled: true,
            role: Role::Sink,
            browser: None,
            policy: Policy::default(),
            hard_block_hosts: vec!["hub.example.ts.net".into()],
            hard_block_names: vec!["__Host-mixtape".into()],
        })
        .unwrap()
    }

    fn c(domain: &str, name: &str) -> serde_json::Value {
        serde_json::json!({ "domain": domain, "name": name, "path": "/", "host_only": false,
            "secure": true, "http_only": true, "same_site": "lax", "expires": null,
            "value": "not-a-real-value" })
    }

    fn injected(domain: &str, name: &str) -> InjectedCookie {
        InjectedCookie {
            key: CookieKey {
                domain: domain.into(),
                name: name.into(),
                path: "/".into(),
            },
            host_only: false,
            expires: None,
            bound_hint: false,
        }
    }

    #[test]
    fn a_sink_applies_an_answer_in_the_protocols_order() {
        let sink = SinkState {
            applied_gen: 4,
            injected: vec![
                injected("a.com", "x"),
                injected("a.com", "y"),
                injected("b.com", "z"),
                injected("c.com", "w"),
            ],
            injected_at: None,
        };
        let a = answer(serde_json::json!({
            "protocol": 1, "enabled": true, "role": "sink", "browser": null,
            "policy": policy(), "generation": 7, "full": false,
            "domains": ["a.com", "d.com"],
            "cookies": [c("a.com", "x"), c("d.com", "n"), c("hub.example.ts.net", "s"),
                        c("d.com", "__Host-mixtape")],
            "delete": [{ "domain": "b.com" }, { "cookie": { "domain": "c.com", "name": "w", "path": "/" } }],
        }));
        let p = plan(&a, &sink, HUB);
        let names = |v: &[(CookieKey, bool)]| -> Vec<String> {
            v.iter()
                .map(|(k, _)| format!("{}/{}", k.domain, k.name))
                .collect()
        };
        assert_eq!(names(&p.delete), ["a.com/y", "b.com/z", "c.com/w"]);
        let set: Vec<String> = p
            .set
            .iter()
            .map(|c| format!("{}/{}", c.meta.key.domain, c.meta.key.name))
            .collect();
        assert_eq!(
            set,
            ["a.com/x", "d.com/n"],
            "hard blocks are never injected"
        );
        let now: Vec<String> = p
            .injected
            .keys()
            .map(|(k, _)| format!("{}/{}", k.domain, k.name))
            .collect();
        assert_eq!(now, ["a.com/x", "d.com/n"]);
        assert_eq!(p.generation, 7);

        // Full: everything injected goes, unless set again.
        let a = answer(serde_json::json!({
            "protocol": 1, "enabled": true, "role": "both", "browser": null,
            "policy": policy(), "generation": 9, "full": true,
            "domains": ["c.com"], "cookies": [c("c.com", "w")], "delete": [],
        }));
        let p = plan(&a, &sink, HUB);
        assert_eq!(names(&p.delete), ["a.com/x", "a.com/y", "b.com/z"]);
        assert_eq!(p.set.len(), 1);

        // Not a sink: remove all, and start over later.
        let a = answer(serde_json::json!({
            "protocol": 1, "enabled": false, "role": "off", "browser": null,
            "policy": policy(), "generation": 12, "delete": ["all"],
        }));
        let p = plan(&a, &sink, HUB);
        assert_eq!(p.delete.len(), 4);
        assert!(p.injected.is_empty());
        assert_eq!(p.generation, 0);
    }

    #[test]
    fn the_hubs_own_host_and_session_cookie_are_blocked_even_when_the_hub_leaves_them_out() {
        let mut bare: PolicyAnswer = serde_json::from_value(policy()).unwrap();
        bare.hard_block_hosts.clear();
        bare.hard_block_names.clear();
        let (hosts, names) = hard_lists(&bare, HUB);
        assert_eq!(hosts, ["hub.example.ts.net"]);
        assert_eq!(names, [HUB_COOKIE]);
        let (hosts, _) = hard_lists(&bare, "http://[fd7a::1]:7443");
        assert_eq!(hosts, ["fd7a::1"]);

        // A source refuses them before anything is serialized.
        let (hosts, names) = hard_lists(&bare, HUB);
        let (hosts, names) = (strs(&hosts), strs(&names));
        let key = |domain: &str, name: &str| CookieKey {
            domain: domain.into(),
            name: name.into(),
            path: "/".into(),
        };
        let mut open = bare.policy.clone();
        open.mode = mixtape_core::cookies::Mode::Blocklist;
        for k in [
            key("hub.example.ts.net", "sid"),
            key("api.hub.example.ts.net", "sid"),
            key("github.com", HUB_COOKIE),
        ] {
            assert_eq!(open.decides(&k, &hosts, &names), Verdict::Revoke, "{k:?}");
        }
        assert_eq!(
            open.decides(&key("github.com", "sid"), &hosts, &names),
            Verdict::Keep
        );

        // A sink never injects them.
        let mut a = serde_json::json!({
            "protocol": 1, "enabled": true, "role": "sink", "browser": null,
            "policy": policy(), "generation": 3, "full": false,
            "domains": ["hub.example.ts.net", "d.com"],
            "cookies": [c("hub.example.ts.net", "s"), c("d.com", "__Host-mixtape"), c("d.com", "n")],
            "delete": [],
        });
        a["policy"]["hard_block_hosts"] = serde_json::json!([]);
        a["policy"]["hard_block_names"] = serde_json::json!([]);
        let a = answer(a);
        let p = plan(&a, &SinkState::default(), HUB);
        let set: Vec<String> = p
            .set
            .iter()
            .map(|c| format!("{}/{}", c.meta.key.domain, c.meta.key.name))
            .collect();
        assert_eq!(set, ["d.com/n"]);
    }

    #[test]
    fn cookies_keep_their_length_and_refuse_non_utf8() {
        let meta = CookieMeta {
            key: CookieKey {
                domain: "example.com".into(),
                name: "n".into(),
                path: "/".into(),
            },
            host_only: true,
            secure: true,
            http_only: false,
            same_site: SameSite::Lax,
            expires: None,
            bound_hint: false,
            source_scheme: mixtape_core::cookies::SourceScheme::Unspecified,
        };
        let c = Cookie::new(meta.clone(), b"abc").unwrap();
        assert_eq!(c.len, 3);
        assert!(Cookie::new(meta, &[0xff, 0xfe]).is_none());
    }

    #[test]
    fn empty_allowlist_skips_opening_or_reading_browser_databases() {
        let tmp = tempfile::tempdir().unwrap();
        // Place a corrupt/unreadable Firefox cookie DB in the home directory: if prepare()
        // tried to open or read it, prepare() would return Err(...).
        let prof = tmp.path().join(".mozilla/firefox/abc.default-release");
        std::fs::create_dir_all(&prof).unwrap();
        std::fs::write(
            tmp.path().join(".mozilla/firefox/profiles.ini"),
            "[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n",
        )
        .unwrap();
        std::fs::write(prof.join("cookies.sqlite"), b"not a valid sqlite database").unwrap();

        let empty_policy = PolicyAnswer {
            protocol: 1,
            enabled: true,
            role: Role::Source,
            browser: Some(Browser::Firefox),
            policy: Policy::default(),
            hard_block_hosts: vec!["hub.example.ts.net".into()],
            hard_block_names: vec![HUB_COOKIE.into()],
        };
        let local = CookiesConfig {
            source: true,
            browsers: vec!["firefox".into()],
            ..CookiesConfig::default()
        };
        let mut engine = Engine::new(Os::Linux);
        // Empty allowlist: returns Ok(None) without ever opening the corrupt DB.
        let got = prepare(tmp.path(), HUB, &local, &mut engine, &empty_policy, 1_000).unwrap();
        assert!(got.is_none());
        assert!(engine.source_status.is_none());

        // Revoke-only allowlist: still cannot keep anything, still skips opening the DB.
        let mut revoke_only = empty_policy.clone();
        revoke_only.policy.rules.push(mixtape_core::cookies::Rule {
            pattern: "bank.example".into(),
            verdict: Verdict::Revoke,
        });
        let got = prepare(tmp.path(), HUB, &local, &mut engine, &revoke_only, 1_000).unwrap();
        assert!(got.is_none());

        // Adding a Keep rule makes prepare() actually open the DB (which now errors on
        // the corrupt file, proving the empty-allowlist early return genuinely skipped it).
        let mut with_keep = empty_policy;
        with_keep.policy.version = 2;
        with_keep.policy.rules.push(mixtape_core::cookies::Rule {
            pattern: "github.com".into(),
            verdict: Verdict::Keep,
        });
        assert!(prepare(tmp.path(), HUB, &local, &mut engine, &with_keep, 1_000).is_err());
    }

    #[test]
    fn allowlist_never_reads_or_reports_non_allowlisted_domains() {
        let tmp = tempfile::tempdir().unwrap();
        let prof = tmp.path().join(".mozilla/firefox/abc.default-release");
        std::fs::create_dir_all(&prof).unwrap();
        std::fs::write(
            tmp.path().join(".mozilla/firefox/profiles.ini"),
            "[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n",
        )
        .unwrap();
        let db = prof.join("cookies.sqlite");
        let sql = "\
CREATE TABLE moz_cookies (id INTEGER PRIMARY KEY, originAttributes TEXT NOT NULL DEFAULT '', name TEXT, value TEXT, host TEXT, path TEXT, expiry INTEGER, isSecure INTEGER, isHttpOnly INTEGER, sameSite INTEGER DEFAULT 0, rawSameSite INTEGER DEFAULT 0);\n\
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('gh', 'gh-val', '.github.com', '/', 4000000000, 1, 1, 1, 1);\n\
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('bank', 'bank-val', '.private-bank.example', '/', 4000000000, 1, 1, 1, 1);\n\
INSERT INTO moz_cookies(name, value, host, path, expiry, isSecure, isHttpOnly, sameSite, rawSameSite) VALUES ('hub', 'hub-val', 'hub.example.ts.net', '/', 4000000000, 1, 1, 1, 1);";
        let Ok(out) = std::process::Command::new("sqlite3")
            .arg(&db)
            .arg(sql)
            .output()
        else {
            return;
        };
        assert!(
            out.status.success(),
            "{}",
            String::from_utf8_lossy(&out.stderr)
        );

        let local = CookiesConfig {
            source: true,
            browsers: vec!["firefox".into()],
            ..CookiesConfig::default()
        };
        let policy = PolicyAnswer {
            protocol: 1,
            enabled: true,
            role: Role::Source,
            browser: Some(Browser::Firefox),
            policy: Policy {
                mode: mixtape_core::cookies::Mode::Allowlist,
                rules: vec![mixtape_core::cookies::Rule {
                    pattern: "github.com".into(),
                    verdict: Verdict::Keep,
                }],
                revoked: Vec::new(),
                version: 1,
            },
            hard_block_hosts: vec!["hub.example.ts.net".into()],
            hard_block_names: vec![HUB_COOKIE.into()],
        };
        let mut engine = Engine::new(Os::Linux);
        let prepared = prepare(tmp.path(), HUB, &local, &mut engine, &policy, 1_000)
            .unwrap()
            .expect("allowlisted domain produces a push");
        let seen_domains: Vec<&str> = prepared.seen.iter().map(|s| s.domain.as_str()).collect();
        assert_eq!(seen_domains, ["github.com"]);
        let cookie_domains: Vec<&str> = prepared
            .cookies
            .iter()
            .map(|c| c.meta.key.domain.as_str())
            .collect();
        assert_eq!(cookie_domains, ["github.com"]);
    }

    #[test]
    fn drift_detection_heals_missing_live_cookies_without_looping_on_expired_or_bound() {
        let now = 1_800_000_000;
        let k = |domain: &str, name: &str| CookieKey {
            domain: domain.into(),
            name: name.into(),
            path: "/".into(),
        };
        let sink = SinkState {
            applied_gen: 12,
            injected: vec![
                // Valid future cookie (present in live)
                InjectedCookie {
                    key: k("google.com", "SID"),
                    host_only: false,
                    expires: Some(now + 3600),
                    bound_hint: false,
                },
                // Session cookie (expires: None)
                InjectedCookie {
                    key: k("flow.google.com", "session"),
                    host_only: true,
                    expires: None,
                    bound_hint: false,
                },
                // Expired cookie (absent from live — must NOT trigger drift)
                InjectedCookie {
                    key: k("example.com", "stale"),
                    host_only: false,
                    expires: Some(now - 10),
                    bound_hint: false,
                },
                // DBSC-bound cookie (absent from live — must NOT trigger drift)
                InjectedCookie {
                    key: k("google.com", "__Secure-1PSIDTS"),
                    host_only: false,
                    expires: Some(now + 3600),
                    bound_hint: true,
                },
                // Legacy state entry without bound_hint flag for known DBSC name
                InjectedCookie {
                    key: k("google.com", "__Secure-3PSIDTS"),
                    host_only: false,
                    expires: None,
                    bound_hint: false,
                },
            ],
            injected_at: Some(now - 60),
        };

        // Both non-expired, non-bound cookies present -> no drift.
        let mut live = BTreeSet::new();
        live.insert((k("google.com", "SID"), false));
        live.insert((k("flow.google.com", "session"), true));
        assert!(!has_live_jar_drift(&sink, &live, now));
        assert_eq!(compute_since(true, true, false, 12), 12);
        // force_full always sends since = 0.
        assert_eq!(compute_since(true, true, true, 12), 0);

        // Drop session cookie -> drift triggers since = 0.
        live.remove(&(k("flow.google.com", "session"), true));
        assert!(has_live_jar_drift(&sink, &live, now));
        assert_eq!(compute_since(true, true, true, 12), 0);

        // Restore session cookie, drop .google.com SID -> drift triggers since = 0.
        live.insert((k("flow.google.com", "session"), true));
        live.remove(&(k("google.com", "SID"), false));
        assert!(has_live_jar_drift(&sink, &live, now));
    }

    #[test]
    fn post_injection_verification_excludes_absent_cookies_and_prevents_loop() {
        let now = 1_800_000_000;
        let a = answer(serde_json::json!({
            "protocol": 1, "enabled": true, "role": "sink", "browser": null,
            "policy": policy(), "generation": 15, "full": true,
            "domains": ["google.com", "flow.google.com"],
            "cookies": [
                { "domain": "google.com", "name": "SID", "path": "/", "host_only": false,
                  "secure": false, "http_only": false, "same_site": "unspecified",
                  "expires": now + 3600, "bound_hint": false, "source_scheme": "secure",
                  "value": "sid-not-real" },
                { "domain": "google.com", "name": "__Secure-1PSIDTS", "path": "/", "host_only": false,
                  "secure": true, "http_only": true, "same_site": "lax",
                  "expires": now + 3600, "bound_hint": true,
                  "value": "dbsc-not-real" },
                { "domain": "google.com", "name": "OLD", "path": "/", "host_only": false,
                  "secure": true, "http_only": true, "same_site": "lax",
                  "expires": now - 60, "bound_hint": false,
                  "value": "expired-not-real" },
                { "domain": "flow.google.com", "name": "dropped_by_chrome", "path": "/", "host_only": true,
                  "secure": true, "http_only": true, "same_site": "lax",
                  "expires": null, "bound_hint": false,
                  "value": "dropped-not-real" }
            ],
            "delete": []
        }));
        let p = plan(&a, &SinkState::default(), HUB);
        assert_eq!(p.set.len(), 4);

        // Simulate Chrome accepting ONLY .google.com/SID (dropping the rest).
        let mut live = BTreeSet::new();
        live.insert((
            CookieKey {
                domain: "google.com".into(),
                name: "SID".into(),
                path: "/".into(),
            },
            false,
        ));
        let verified = verify_injection(p.injected, &p.set, &[], &live, now);

        // Only SID is recorded in cookies.json; absent cookies are NEVER recorded.
        assert_eq!(verified.landed, 1);
        assert_eq!(verified.injected.len(), 1);
        assert_eq!(verified.injected[0].key.domain, "google.com");
        assert_eq!(verified.injected[0].key.name, "SID");

        // Only the non-expired, non-bound absent cookie triggers a warning (no false alarms
        // for __Secure-1PSIDTS or OLD).
        assert_eq!(verified.missing.len(), 1);
        assert_eq!(verified.missing[0].domain, "flow.google.com");
        assert_eq!(verified.missing[0].name, "dropped_by_chrome");

        // Subsequent background tick sees only verified cookies in sink.injected -> no drift loop!
        let next_sink = SinkState {
            applied_gen: p.generation,
            injected: verified.injected,
            injected_at: Some(now),
        };
        assert!(
            !has_live_jar_drift(&next_sink, &live, now),
            "persistently dropped cookie excluded from sink.injected must not trigger an infinite full-pull loop"
        );
    }
}
