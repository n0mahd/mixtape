//! `/cookies` and its forms, and Settings' Cookies switch. Pages show metadata only:
//! domains, cookie names and flags, never a value.
//!
//! Turning cookie sync on, widening the policy to a blocklist (every site but those
//! revoked) and "Revoke all" each need a fresh passkey tap (grants [`CONFIRM_COOKIES_ON`],
//! [`CONFIRM_COOKIES_BLOCKLIST`] and [`CONFIRM_COOKIES_REVOKE_ALL`]); turning it off or
//! narrowing back to an allowlist never does, so stopping is always one click.

use std::collections::BTreeSet;
use std::sync::Arc;

use askama::Template;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, HeaderValue};
use axum::response::Response;
use mixtape_core::cookies::{Browser, CookieMeta, KeyringIssue, Mode, Role, Status};
use serde::Deserialize;

use super::{CookieStore, CookieTarget, Index, StoreError, entry_name};
use crate::change::{Owner, csrf_form, form_error, render_html, respond_local};
use crate::edit::{Writer, forbidden};
use crate::views::{Choice, Page};
use crate::{AppError, AppState};

/// The tap that turns cookie sync on.
pub(crate) const CONFIRM_COOKIES_ON: &str = "cookies_on";
/// The tap that widens the policy to a blocklist: every site syncs but those revoked.
pub(crate) const CONFIRM_COOKIES_BLOCKLIST: &str = "cookies_blocklist";
/// The tap that revokes every synced cookie.
pub(crate) const CONFIRM_COOKIES_REVOKE_ALL: &str = "cookies_revoke_all";

/// Whether the owner turned cookie sync on.
pub(crate) fn enabled(s: &AppState) -> bool {
    s.cookies.is_some() && s.writer.as_ref().is_some_and(|w| w.settings().cookies)
}

/// "in 13 days", "in 3 h", "Session" or "Expired".
fn expiry(meta: &CookieMeta, now: i64) -> (String, bool) {
    match meta.expires {
        None => ("Session".to_owned(), false),
        Some(e) if e <= now => ("Expired".to_owned(), true),
        Some(e) => {
            let s = e - now;
            let text = match s {
                s if s < 90 * 60 => format!("in {} min", (s / 60).max(1)),
                s if s < 36 * 3600 => format!("in {} h", s / 3600),
                s => format!("in {} days", s / 86_400),
            };
            (text, false)
        }
    }
}

fn ago(at: Option<i64>) -> String {
    at.map_or_else(String::new, |t| {
        crate::views::ago(u64::try_from(t).unwrap_or_default())
    })
}

/// Grouping key for sink-browser readiness hints so identical warnings across multiple
/// machines consolidate into one shared notice instead of repeating per card.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord)]
enum SinkHintKind {
    NotListening(u16),
    ReadyToReceive,
}

/// Actionable readiness hint for a machine configured to share or receive sign-ins.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct MachineHint {
    pub text: String,
    pub command: String,
    /// True when the machine hit a read/decrypt issue rather than just waiting.
    pub warn: bool,
    /// Prominent Mixtape Desktop button label when this row is the matching local desktop
    /// machine (links to `/_desktop/this-machine#browser-signins`).
    pub desktop_action: Option<&'static str>,
    sink_kind: Option<SinkHintKind>,
}

/// One paired client on the Machines sheet.
#[derive(Debug, Clone)]
pub(crate) struct MachineRow {
    pub id: String,
    pub name: String,
    pub consent_source: bool,
    pub role: &'static str,
    pub browsers: Vec<Choice>,
    /// "Injected 4 min ago · Chrome", "Browser not open", or "".
    pub sink_line: String,
    /// Actionable next step when the machine is configured but not yet ready to sync.
    pub hint: Option<MachineHint>,
}

impl MachineRow {
    /// Whether the hub assigned this machine a Source role (`source` or `both`).
    pub(crate) fn is_source(&self) -> bool {
        matches!(self.role, "source" | "both")
    }

    /// Whether the hub assigned this machine a Sink role (`sink` or `both`).
    pub(crate) fn is_sink(&self) -> bool {
        matches!(self.role, "sink" | "both")
    }

    /// The currently selected browser slug, or `""` for Any browser.
    pub(crate) fn selected_browser(&self) -> &str {
        self.browsers
            .iter()
            .find(|b| b.checked)
            .map_or("", |b| b.value.as_str())
    }

    /// The segmented control's keys: value, label, pressed.
    pub(crate) fn roles(&self) -> Vec<(&'static str, &'static str, bool)> {
        [
            ("off", "Off"),
            ("source", "Shares sign-ins"),
            ("sink", "Receives sign-ins"),
            ("both", "Both"),
        ]
        .into_iter()
        .map(|(v, l)| (v, l, v == self.role))
        .collect()
    }

    /// Plain-English label for the machine's current role (for read-only display).
    pub(crate) fn role_label(&self) -> &'static str {
        match self.role {
            "source" => "Shares sign-ins",
            "sink" => "Receives sign-ins",
            "both" => "Both",
            _ => "Off",
        }
    }
}

/// Extracts the paired desktop machine's client id from a `MixtapeDesktop/2+` `User-Agent`
/// carrying `MixtapeClient/<id>`, strictly validating `^[A-Za-z0-9_-]{1,32}$`.
pub(crate) fn desktop_client_id(headers: &HeaderMap) -> Option<String> {
    let ua = headers.get(axum::http::header::USER_AGENT)?.to_str().ok()?;
    if !crate::is_desktop_v2_ua(ua) {
        return None;
    }
    ua.split_ascii_whitespace().find_map(|tok| {
        let id = tok.strip_prefix("MixtapeClient/")?;
        if !id.is_empty()
            && id.len() <= 32
            && id
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_'))
        {
            Some(id.to_owned())
        } else {
            None
        }
    })
}

/// One domain in the list.
#[derive(Debug, Clone)]
pub(crate) struct DomainRow {
    pub domain: String,
    /// The drawer's id: `cd-` and the domain's hash.
    pub id: String,
    pub count: usize,
    pub source: String,
    pub sinks: String,
    pub synced: String,
    pub status: Status,
    /// True when the hub actually holds sealed cookies for this domain.
    pub in_vault: bool,
    pub new: bool,
    pub has_rule: bool,
}

/// One domain discovered read-only from paired machines' browsers (domain name + machines +
/// browsers only; never cookie names, counts, or values).
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct DiscoveredRow {
    pub domain: String,
    pub machines: Vec<String>,
    pub browsers: Vec<String>,
}

/// The `/cookies` page.
#[derive(Debug)]
pub(crate) struct CookiesView {
    pub domains_kept: usize,
    pub cookies_kept: usize,
    pub revoked: usize,
    pub machines: Vec<MachineRow>,
    /// Identical sink-browser hints shared by two or more machines, shown once under Machines.
    pub shared_hints: Vec<MachineHint>,
    pub blocklist: bool,
    pub hub_host: String,
    pub rows: Vec<DomainRow>,
    /// Discovered browser domains not yet in the allowlist and not blocklisted.
    pub discovered: Vec<DiscoveredRow>,
    pub q: String,
    pub shows: Vec<Choice>,
    /// True when at least one sharing machine is configured on the hub but still has a
    /// readiness hint (e.g. waiting for local consent or keyring access).
    pub sources_waiting: bool,
}

fn machine_name(clients: &[crate::clients::Client], id: &str) -> String {
    clients
        .iter()
        .find(|c| c.id == id)
        .map_or_else(|| "a removed machine".to_owned(), |c| c.machine.clone())
}

fn sink_line(m: &super::MachineState) -> String {
    let Some(sink) = m.sink else {
        return String::new();
    };
    if !sink.open {
        return "Browser not open".to_owned();
    }
    match sink.injected_at {
        Some(t) => format!("Injected {} · {}", ago(Some(t)), sink.browser.name()),
        None => format!("Waiting to inject · {}", sink.browser.name()),
    }
}

fn source_hint(src: mixtape_core::cookies::SourceStatus) -> Option<MachineHint> {
    if let Some(issue) = src.keyring_issue
        && src.undecryptable > 0
    {
        let (text, command) = match issue {
            KeyringIssue::ToolMissing => (
                format!(
                    "Can't decrypt {} cookies: install libsecret (secret-tool) or kwallet-query on this machine.",
                    src.undecryptable
                ),
                "mxtp cookies doctor",
            ),
            KeyringIssue::Unavailable => (
                format!(
                    "Can't decrypt {} cookies: unlock the login keyring and open the browser once.",
                    src.undecryptable
                ),
                "mxtp cookies sync",
            ),
            KeyringIssue::KeychainDenied => (
                format!(
                    "macOS Keychain access is needed to decrypt {} cookies: unlock Keychain and choose Allow.",
                    src.undecryptable
                ),
                "mxtp cookies doctor",
            ),
        };
        return Some(MachineHint {
            text,
            command: command.to_owned(),
            warn: true,
            desktop_action: None,
            sink_kind: None,
        });
    }
    if src.no_browsers {
        return Some(MachineHint {
            text: "No supported browser cookie store was found on this machine.".to_owned(),
            command: "mxtp cookies doctor".to_owned(),
            warn: true,
            desktop_action: None,
            sink_kind: None,
        });
    }
    if src.undecryptable > 0 {
        return Some(MachineHint {
            text: format!(
                "{} cookies couldn't be decrypted on this machine.",
                src.undecryptable
            ),
            command: "mxtp cookies doctor".to_owned(),
            warn: true,
            desktop_action: None,
            sink_kind: None,
        });
    }
    None
}

/// Actionable readiness hint when a configured sharing or receiving machine is blocked on local
/// consent, keyring decryption, missing browsers, or an unreachable sink CDP port.
/// Receiving cookies is hub-controlled and needs no local consent step.
fn machine_hint(
    m: &super::MachineState,
    machine: &str,
    is_this_machine: bool,
) -> Option<MachineHint> {
    if m.role == Role::Off {
        return None;
    }
    if m.role.sources() && !m.consent.source {
        return Some(if is_this_machine {
            MachineHint {
                text: "Approve sharing sign-ins on this machine to start syncing.".to_owned(),
                command: "mxtp cookies enable --source".to_owned(),
                warn: false,
                desktop_action: Some("Share sign-ins from this machine"),
                sink_kind: None,
            }
        } else {
            MachineHint {
                text: format!(
                    "Waiting for {machine} to approve sharing. Open Mixtape Desktop on {machine} → This machine → Share this browser's sign-ins."
                ),
                command: "mxtp cookies enable --source".to_owned(),
                warn: false,
                desktop_action: None,
                sink_kind: None,
            }
        });
    }
    if m.role.sources()
        && m.consent.source
        && let Some(src) = m.source
        && let Some(hint) = source_hint(src)
    {
        return Some(hint);
    }
    if m.role.sinks() {
        match m.sink {
            Some(sink) if !sink.open => {
                let port = sink.cdp_port.unwrap_or(9223);
                return Some(if is_this_machine {
                    MachineHint {
                        text: format!("No synced browser open on this machine (port {port})."),
                        command: "mxtp cookies launch".to_owned(),
                        warn: false,
                        desktop_action: Some("Open synced browser"),
                        sink_kind: Some(SinkHintKind::NotListening(port)),
                    }
                } else {
                    MachineHint {
                        text: format!(
                            "No synced browser open on {machine} (port {port}). Open Mixtape Desktop on {machine} → This machine → Open synced browser."
                        ),
                        command: "mxtp cookies launch".to_owned(),
                        warn: false,
                        desktop_action: None,
                        sink_kind: Some(SinkHintKind::NotListening(port)),
                    }
                });
            }
            None => {
                return Some(if is_this_machine {
                    MachineHint {
                        text: "Ready to receive once a synced browser is open on this machine."
                            .to_owned(),
                        command: "mxtp cookies launch".to_owned(),
                        warn: false,
                        desktop_action: Some("Open synced browser"),
                        sink_kind: Some(SinkHintKind::ReadyToReceive),
                    }
                } else {
                    MachineHint {
                        text: format!(
                            "Ready to receive on {machine}. Open Mixtape Desktop on {machine} → This machine → Open synced browser."
                        ),
                        command: "mxtp cookies launch".to_owned(),
                        warn: false,
                        desktop_action: None,
                        sink_kind: Some(SinkHintKind::ReadyToReceive),
                    }
                });
            }
            Some(_) => {}
        }
    }
    None
}

/// The Machines sheet: one row per paired client, plus any consolidated sink-browser hints
/// shared by two or more machines so identical warnings aren't repeated on every card.
fn machine_rows(
    idx: &Index,
    clients: &[crate::clients::Client],
    local_client_id: Option<&str>,
) -> (Vec<MachineRow>, Vec<MachineHint>) {
    let mut rows: Vec<MachineRow> = clients
        .iter()
        .map(|c| {
            let m = idx.machines.get(&c.id).cloned().unwrap_or_default();
            let mut browsers = vec![Choice {
                value: String::new(),
                label: "Any browser".to_owned(),
                checked: m.browser.is_none(),
                disabled: false,
            }];
            let mut list = m.browsers.clone();
            if let Some(b) = m.browser
                && !list.contains(&b)
            {
                list.push(b);
            }
            browsers.extend(list.into_iter().map(|b| Choice {
                value: b.slug().to_owned(),
                label: b.name().to_owned(),
                checked: m.browser == Some(b),
                disabled: false,
            }));
            let same_name = clients.iter().filter(|o| o.machine == c.machine).count() > 1;
            let name = if same_name {
                format!("{} · {}", c.machine, c.user)
            } else {
                c.machine.clone()
            };
            let is_this_machine = local_client_id.is_some_and(|id| id == c.id);
            let hint = machine_hint(&m, &name, is_this_machine);
            // Don't repeat "Browser not open" in the status line when the card's own hint
            // already explains that no Chromium browser is listening.
            let show_sink_line = m.role.sinks()
                && !matches!(
                    hint.as_ref().and_then(|h| h.sink_kind),
                    Some(SinkHintKind::NotListening(_))
                );
            MachineRow {
                id: c.id.clone(),
                name,
                consent_source: m.consent.source,
                role: m.role.slug(),
                browsers,
                sink_line: if show_sink_line {
                    sink_line(&m)
                } else {
                    String::new()
                },
                hint,
            }
        })
        .collect();

    // Consolidate identical sink-browser hints shared across two or more remote machines
    // (a matching local desktop machine keeps its own inline Open synced browser button).
    let mut groups: std::collections::BTreeMap<SinkHintKind, Vec<usize>> =
        std::collections::BTreeMap::new();
    for (i, row) in rows.iter().enumerate() {
        if let Some(hint) = row.hint.as_ref()
            && hint.desktop_action.is_none()
            && let Some(kind) = hint.sink_kind
        {
            groups.entry(kind).or_default().push(i);
        }
    }
    let mut shared_hints = Vec::new();
    for (kind, idxs) in groups {
        if idxs.len() < 2 {
            continue;
        }
        let names: Vec<String> = idxs.iter().map(|&i| rows[i].name.clone()).collect();
        let list = names.join(", ");
        for &i in &idxs {
            rows[i].hint = None;
            if matches!(kind, SinkHintKind::NotListening(_)) {
                "Browser not open".clone_into(&mut rows[i].sink_line);
            }
        }
        let text = match kind {
            SinkHintKind::NotListening(port) => format!(
                "No synced browser open on {list} (port {port}). Open Mixtape Desktop on those machines → This machine → Open synced browser."
            ),
            SinkHintKind::ReadyToReceive => format!(
                "Ready to receive on {list}. Open Mixtape Desktop on those machines → This machine → Open synced browser."
            ),
        };
        shared_hints.push(MachineHint {
            text,
            command: "mxtp cookies launch".to_owned(),
            warn: false,
            desktop_action: None,
            sink_kind: Some(kind),
        });
    }
    (rows, shared_hints)
}

/// The Synced / Blocked / All filter (plus Not synced when any exist, and New in blocklist mode).
fn show_choices(
    show: &str,
    blocklist: bool,
    kept: usize,
    not_synced: usize,
    revoked: usize,
    all: usize,
) -> Vec<Choice> {
    let mut counts = vec![("kept", "Synced", kept)];
    if not_synced > 0 {
        counts.push(("not", "Not synced", not_synced));
    }
    counts.push(("revoked", "Blocked", revoked));
    counts.push(("all", "All", all));
    let show = if (blocklist && show == "new") || counts.iter().any(|(v, _, _)| *v == show) {
        show
    } else {
        "all"
    };
    let mut shows: Vec<Choice> = counts
        .into_iter()
        .map(|(v, l, n)| Choice {
            value: v.to_owned(),
            label: if all > 0 {
                format!("{l} ({n})")
            } else {
                l.to_owned()
            },
            checked: v == show,
            disabled: false,
        })
        .collect();
    if blocklist && show == "new" {
        shows.push(Choice {
            value: "new".to_owned(),
            label: "New".to_owned(),
            checked: true,
            disabled: false,
        });
    }
    shows
}

fn status_rank(s: Status) -> u8 {
    match s {
        Status::Kept => 0,
        Status::NotSynced => 1,
        Status::Revoked => 2,
    }
}

fn domain_row(
    idx: &Index,
    clients: &[crate::clients::Client],
    sinks: &[String],
    d: &str,
    status: Status,
    new: bool,
) -> DomainRow {
    let entry = idx.domains.get(d);
    let seen = idx.seen.get(d);
    let seen_count = seen.map_or(0, |s| s.by.values().copied().max().unwrap_or(0));
    let source = match (entry, seen) {
        (Some(e), _) => machine_name(clients, &e.source),
        (None, Some(s)) => {
            s.by.keys()
                .map(|id| machine_name(clients, id))
                .collect::<Vec<_>>()
                .join(", ")
        }
        _ => String::new(),
    };
    let has_rule = idx.policy.rules.iter().any(|r| r.pattern == d)
        || idx.policy.revoked.iter().any(|k| k.domain == d);
    DomainRow {
        domain: d.to_owned(),
        id: format!("cd-{}", entry_name(d)),
        count: entry.map_or(usize::try_from(seen_count).unwrap_or(0), |e| {
            e.cookies.len()
        }),
        source,
        sinks: if status == Status::Kept {
            sinks.join(", ")
        } else {
            String::new()
        },
        synced: ago(entry.map(|e| e.updated)),
        status,
        in_vault: entry.is_some(),
        new,
        has_rule,
    }
}

/// Builds the page's view from the index and the paired clients.
pub(crate) fn view(
    idx: &Index,
    hub_host: &str,
    clients: &[crate::clients::Client],
    q: &str,
    show: &str,
    local_client_id: Option<&str>,
) -> CookiesView {
    let blocklist = idx.policy.mode == Mode::Blocklist;
    let hard = [hub_host];
    let mut names: BTreeSet<&str> = idx.domains.keys().map(String::as_str).collect();
    names.extend(idx.seen.keys().map(String::as_str));
    names.extend(
        idx.policy
            .rules
            .iter()
            .map(|r| r.pattern.as_str())
            .filter(|p| !p.starts_with('*')),
    );
    let sinks: Vec<String> = idx
        .machines
        .iter()
        .filter(|(id, m)| m.role.sinks() && clients.iter().any(|c| c.id == **id))
        .map(|(id, _)| machine_name(clients, id))
        .collect();
    let q = q.trim().to_ascii_lowercase();
    let (mut domains_kept, mut cookies_kept, mut not_synced, mut revoked) = (0, 0, 0, 0);
    let mut classified = Vec::with_capacity(names.len());
    for d in names {
        let status = idx.policy.domain_status(d, &hard);
        let entry = idx.domains.get(d);
        let seen = idx.seen.get(d);
        match status {
            Status::Kept => {
                domains_kept += 1;
                cookies_kept += entry.map_or(0, |e| e.cookies.len());
            }
            Status::Revoked => revoked += 1,
            Status::NotSynced => not_synced += 1,
        }
        classified.push((d, status, entry, seen));
    }
    let total = classified.len();
    let effective_show = if matches!(show, "all" | "kept" | "revoked")
        || (show == "not" && not_synced > 0)
        || (show == "new" && blocklist)
    {
        show
    } else if q.is_empty() && domains_kept > 0 {
        "kept"
    } else {
        "all"
    };
    let mut rows = Vec::new();
    for (d, status, entry, seen) in classified {
        let new = blocklist
            && status == Status::NotSynced
            && seen.is_some_and(|s| !s.reviewed && !s.by.is_empty());
        let shown = match effective_show {
            "kept" => status == Status::Kept,
            "not" => status == Status::NotSynced,
            "revoked" => status == Status::Revoked,
            "new" => new,
            _ => true,
        };
        let matches = q.is_empty()
            || d.contains(&q)
            || entry.is_some_and(|e| {
                e.cookies
                    .iter()
                    .any(|c| c.key.name.to_ascii_lowercase().contains(&q))
            });
        if shown && matches {
            rows.push(domain_row(idx, clients, &sinks, d, status, new));
        }
    }
    rows.sort_by(|a, b| {
        status_rank(a.status)
            .cmp(&status_rank(b.status))
            .then_with(|| a.domain.cmp(&b.domain))
    });
    let (machines, shared_hints) = machine_rows(idx, clients, local_client_id);
    let sources_waiting = machines.iter().any(|m| m.is_source() && m.hint.is_some());
    let shows = show_choices(
        effective_show,
        blocklist,
        domains_kept,
        not_synced,
        revoked,
        total,
    );
    let discovered = discovered_rows(idx, hub_host, clients, &q);
    CookiesView {
        domains_kept,
        cookies_kept,
        revoked,
        machines,
        shared_hints,
        blocklist,
        hub_host: hub_host.to_owned(),
        rows,
        discovered,
        q,
        shows,
        sources_waiting,
    }
}

/// Aggregates zero-decryption discovered browser domains across paired machines, strictly
/// excluding anything already allowlisted, blocklisted/revoked, hard-blocked (hub host),
/// or on the default sensitive-domain blocklist.
pub(crate) fn discovered_rows(
    idx: &Index,
    hub_host: &str,
    clients: &[crate::clients::Client],
    q: &str,
) -> Vec<DiscoveredRow> {
    if idx.policy.mode == Mode::Blocklist {
        return Vec::new();
    }
    let hard = [hub_host];
    let q = q.trim().to_ascii_lowercase();
    let mut grouped: std::collections::BTreeMap<String, (BTreeSet<String>, BTreeSet<Browser>)> =
        std::collections::BTreeMap::new();
    for client in clients {
        let Some(report) = client.report.as_ref() else {
            continue;
        };
        for item in &report.cookie_domains_discovered {
            let Some(domain) =
                mixtape_core::cookies::normalize_discovered_cookie_domain(&item.domain)
            else {
                continue;
            };
            if !hub_host.is_empty() && mixtape_core::cookies::rule_matches(hub_host, &domain) {
                continue;
            }
            if idx.policy.domain_status(&domain, &hard) != Status::NotSynced {
                continue;
            }
            if idx.domains.contains_key(&domain)
                || idx
                    .policy
                    .rules
                    .iter()
                    .any(|r| mixtape_core::cookies::rule_matches(&r.pattern, &domain))
            {
                continue;
            }
            let entry = grouped.entry(domain).or_default();
            entry.0.insert(client.machine.clone());
            for &b in &item.browsers {
                entry.1.insert(b);
            }
        }
    }
    grouped
        .into_iter()
        .filter_map(|(domain, (machines, browsers))| {
            let machines: Vec<String> = machines.into_iter().collect();
            let browsers: Vec<String> = browsers.into_iter().map(|b| b.name().to_owned()).collect();
            if !q.is_empty()
                && !domain.contains(&q)
                && !machines.iter().any(|m| m.to_ascii_lowercase().contains(&q))
                && !browsers.iter().any(|b| b.to_ascii_lowercase().contains(&q))
            {
                return None;
            }
            Some(DiscoveredRow {
                domain,
                machines,
                browsers,
            })
        })
        .collect()
}

/// Home's tile line and To review's "new domains" lines.
#[derive(Debug, Clone)]
pub(crate) struct HomeFacts {
    pub cookies: usize,
    pub detail: String,
    /// "3 new domains seen on laptop", one per machine.
    pub new: Vec<String>,
}

/// What Home shows of cookie sync, when it is on.
pub(crate) async fn home(s: &AppState) -> Option<HomeFacts> {
    if !enabled(s) {
        return None;
    }
    let store = store_of(s).ok()?;
    let w = s.writer.as_ref()?;
    let idx = super::blocking(Arc::clone(&store), CookieStore::index)
        .await
        .ok()?;
    let clients = w.clients.list();
    let v = view(&idx, store.hub_host(), &clients, "", "all", None);
    let mut per: std::collections::BTreeMap<String, usize> = std::collections::BTreeMap::new();
    for r in v.rows.iter().filter(|r| r.new) {
        if let Some(s) = idx.seen.get(&r.domain) {
            for id in s.by.keys() {
                *per.entry(machine_name(&clients, id)).or_default() += 1;
            }
        }
    }
    let new = per
        .into_iter()
        .map(|(m, n)| {
            let what = if n == 1 { "domain" } else { "domains" };
            format!("{n} new {what} seen on {m}")
        })
        .collect();
    let kept_word = if v.domains_kept == 1 {
        "domain"
    } else {
        "domains"
    };
    let detail = match (v.domains_kept, v.revoked) {
        (0, 0) => "No domains synced yet".to_owned(),
        (kept, 0) => format!("{kept} {kept_word} synced"),
        (0, revoked) => format!("{revoked} blocked"),
        (kept, revoked) => format!("{kept} {kept_word} synced · {revoked} blocked"),
    };
    Some(HomeFacts {
        cookies: v.cookies_kept,
        detail,
        new,
    })
}

// ---------------------------------------------------------------- pages

#[derive(Template)]
#[template(path = "cookies_off.html")]
struct OffPage {
    page: Page,
}

#[derive(Template)]
#[template(path = "cookies.html")]
struct CookiesPage {
    page: Page,
    v: CookiesView,
    show: String,
}

#[derive(Template)]
#[template(path = "cookies_drawer.html")]
struct DrawerPage {
    page: Page,
    d: Drawer,
}

/// One domain's drawer.
#[derive(Debug)]
pub(crate) struct Drawer {
    pub id: String,
    pub domain: String,
    pub status: Status,
    pub rows: Vec<CookieRow>,
    /// "12 cookies seen on laptop" for a domain with nothing sealed.
    pub seen_line: String,
    pub locked: bool,
    /// Single cookies the owner revoked here: (name, path).
    pub revoked: Vec<(String, String)>,
}

/// One cookie's metadata row.
#[derive(Debug)]
pub(crate) struct CookieRow {
    pub name: String,
    pub path: String,
    pub chips: Vec<String>,
    pub expiry: String,
    pub expired: bool,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct CookiesQuery {
    #[serde(default)]
    q: String,
    #[serde(default)]
    show: String,
}

/// `GET /cookies`.
pub(crate) async fn page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<CookiesQuery>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    let frame = s.frame().await?;
    let mut page = s.page_frame(&headers, "/cookies", "Cookies", &frame);
    let Some(store) = s
        .cookies
        .as_ref()
        .filter(|_| w.settings().cookies)
        .map(|h| Arc::clone(h) as Arc<dyn CookieStore>)
    else {
        return render_html(OffPage { page });
    };
    let idx = super::blocking(Arc::clone(&store), CookieStore::index)
        .await
        .map_err(|e| AppError::Bad(e.message().to_owned()))?;
    let local_client = desktop_client_id(&headers);
    let v = view(
        &idx,
        store.hub_host(),
        &w.clients.list(),
        &q.q,
        &q.show,
        local_client.as_deref(),
    );
    let domains = v.domains_kept;
    page.totals = format!(
        "{domains} {} · {} {}",
        if domains == 1 { "domain" } else { "domains" },
        v.cookies_kept,
        if v.cookies_kept == 1 {
            "cookie"
        } else {
            "cookies"
        }
    );
    let show = v
        .shows
        .iter()
        .find(|c| c.checked)
        .map_or_else(|| "all".to_owned(), |c| c.value.clone());
    render_html(CookiesPage { page, v, show })
}

/// `GET /cookies/d/{domain}/drawer`: one domain's cookies, metadata only.
pub(crate) async fn drawer(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(domain): Path<String>,
) -> Result<Response, AppError> {
    let w = crate::edit::writer(&s)?;
    let store: Arc<dyn CookieStore> = s
        .cookies
        .as_ref()
        .filter(|_| w.settings().cookies)
        .map(|h| Arc::clone(h) as Arc<dyn CookieStore>)
        .ok_or(AppError::NotFound)?;
    let domain =
        mixtape_core::cookies::normalize_domain(&domain).map_err(|_| AppError::NotFound)?;
    let idx = super::blocking(Arc::clone(&store), CookieStore::index)
        .await
        .map_err(|e| AppError::Bad(e.message().to_owned()))?;
    let mut h = headers;
    h.insert(crate::fragments::INTERNAL, HeaderValue::from_static("1"));
    let frame = s.frame().await?;
    let page = s.page_frame(&h, "/cookies", "Cookies", &frame);
    let now = super::now();
    let hard = [store.hub_host()];
    let entry = idx.domains.get(&domain);
    let rows = entry.map_or_else(Vec::new, |e| {
        e.cookies
            .iter()
            .map(|c| {
                let mut chips = Vec::new();
                if c.http_only {
                    chips.push("HttpOnly".to_owned());
                }
                if c.secure {
                    chips.push("Secure".to_owned());
                }
                if !c.same_site.label().is_empty() {
                    chips.push(format!("SameSite={}", c.same_site.label()));
                }
                if c.bound_hint {
                    chips.push("Bound".to_owned());
                }
                let (expiry, expired) = expiry(c, now);
                CookieRow {
                    name: c.key.name.clone(),
                    path: c.key.path.clone(),
                    chips,
                    expiry,
                    expired,
                }
            })
            .collect()
    });
    let clients = w.clients.list();
    let seen_line = match (entry, idx.seen.get(&domain)) {
        (None, Some(seen)) if !seen.by.is_empty() => seen
            .by
            .iter()
            .map(|(id, n)| {
                let what = if *n == 1 { "cookie" } else { "cookies" };
                format!("{n} {what} seen on {}", machine_name(&clients, id))
            })
            .collect::<Vec<_>>()
            .join(" · "),
        _ => String::new(),
    };
    let revoked = idx
        .policy
        .revoked
        .iter()
        .filter(|k| k.domain == domain)
        .map(|k| (k.name.clone(), k.path.clone()))
        .collect();
    let d = Drawer {
        revoked,
        id: format!("cd-{}", entry_name(&domain)),
        status: idx.policy.domain_status(&domain, &hard),
        locked: mixtape_core::cookies::rule_matches(store.hub_host(), &domain),
        domain,
        rows,
        seen_line,
    };
    render_html(DrawerPage { page, d })
}

// ---------------------------------------------------------------- forms

/// Where a cookie form goes after: back to `/cookies`, keeping a filter.
fn next_of(next: &str) -> String {
    let n = crate::auth::safe_next(next);
    if n.starts_with("/cookies") || n.starts_with("/settings") {
        n
    } else {
        "/cookies".to_owned()
    }
}

async fn done(s: &AppState, headers: &HeaderMap, next: &str) -> Response {
    respond_local(s, headers, next).await
}

fn store_of(s: &AppState) -> Result<Arc<dyn CookieStore>, AppError> {
    s.cookies
        .as_ref()
        .map(|h| Arc::clone(h) as Arc<dyn CookieStore>)
        .ok_or(AppError::NotFound)
}

fn need_on(w: &Writer) -> Result<(), AppError> {
    if w.settings().cookies {
        Ok(())
    } else {
        Err(AppError::Bad(
            "Cookie sync is off. Turn it on in Settings first.".to_owned(),
        ))
    }
}

fn failed(headers: &HeaderMap, e: &StoreError) -> Response {
    form_error(headers, AppError::Bad(e.message().to_owned()))
}

csrf_form! {
    pub(crate) struct ToggleForm {
        #[serde(default)]
        on: String,
        #[serde(default)]
        grant: String,
        #[serde(default)]
        next: String,
    }
}

csrf_form! {
    pub(crate) struct DomainForm {
        #[serde(default)]
        domain: String,
        #[serde(default)]
        name: String,
        #[serde(default)]
        path: String,
        #[serde(default)]
        next: String,
    }
}

csrf_form! {
    pub(crate) struct RevokeAllForm {
        #[serde(default)]
        grant: String,
    }
}

csrf_form! {
    pub(crate) struct ModeForm {
        #[serde(default)]
        mode: String,
        /// A fresh tap's grant, needed to widen an allowlist to a blocklist.
        #[serde(default)]
        grant: String,
    }
}

csrf_form! {
    pub(crate) struct RoleForm {
        /// The segmented key pressed, if one was.
        #[serde(default)]
        role: String,
        /// The role shown when the browser picker changed instead.
        #[serde(default)]
        current: String,
        #[serde(default)]
        browser: String,
    }
}

/// `POST /settings/cookies`: `on=1` with a fresh tap's grant turns cookie sync on;
/// `on=0` turns it off at once (vault emptied, machines told to remove what they
/// injected), with no tap.
pub(crate) async fn toggle(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<ToggleForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    let f = &owner.body.0;
    let next = if f.next.is_empty() {
        "/settings#browser-signins".to_owned()
    } else {
        next_of(&f.next)
    };
    let turn_on = f.on == "1";
    if turn_on && !owner.use_grant(&headers, &f.grant, CONFIRM_COOKIES_ON) {
        return Ok(form_error(
            &headers,
            AppError::Bad("Confirm with your passkey to turn on cookie sync.".to_owned()),
        ));
    }
    let w = &owner.w;
    let mut settings = w.settings();
    if settings.cookies == turn_on {
        return Ok(done(&s, &headers, &next).await);
    }
    settings.cookies = turn_on;
    if turn_on {
        if let Err(e) = w.save_settings(settings) {
            return Ok(form_error(&headers, AppError::Bad(e)));
        }
        if let Err(e) = super::blocking(store, CookieStore::on).await {
            return Ok(failed(&headers, &e));
        }
        tracing::warn!("cookie sync turned on");
    } else {
        // Off first in the settings, so no machine is answered with cookies after this.
        if let Err(e) = w.save_settings(settings) {
            return Ok(form_error(&headers, AppError::Bad(e)));
        }
        if let Err(e) = super::blocking(store, CookieStore::off).await {
            return Ok(failed(&headers, &e));
        }
        if let Err(e) = w.clients.clear_cookie_domains_discovered() {
            tracing::warn!("discovered cookie domains not cleared: {e}");
        }
        tracing::warn!("cookie sync turned off; the vault was emptied");
    }
    s.ui_events.bump();
    Ok(done(&s, &headers, &next).await)
}

fn cookie_of(f: &DomainForm) -> Option<CookieTarget> {
    (!f.name.is_empty()).then(|| {
        let path = if f.path.is_empty() { "/" } else { &f.path };
        CookieTarget::new(f.name.clone(), path)
    })
}

/// `POST /cookies/keep`.
pub(crate) async fn keep(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    if let Err(e) = need_on(&w) {
        return Ok(form_error(&headers, e));
    }
    let cookie = cookie_of(&f);
    let domain = f.domain.clone();
    match super::blocking(store, move |st| st.keep(&domain, cookie)).await {
        Ok(()) => Ok(done(&s, &headers, &next_of(&f.next)).await),
        Err(e) => Ok(failed(&headers, &e)),
    }
}

/// `POST /cookies/remove`: deletes the site's rule and purges any cookies no longer kept.
pub(crate) async fn remove(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    let domain = f.domain.clone();
    match super::blocking(store, move |st| st.remove(&domain).map(|_| ())).await {
        Ok(()) => Ok(done(&s, &headers, &next_of(&f.next)).await),
        Err(e) => Ok(failed(&headers, &e)),
    }
}

/// `POST /cookies/revoke`.
pub(crate) async fn revoke(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    let cookie = cookie_of(&f);
    let domain = f.domain.clone();
    match super::blocking(store, move |st| st.revoke(&domain, cookie)).await {
        Ok(()) => Ok(done(&s, &headers, &next_of(&f.next)).await),
        Err(e) => Ok(failed(&headers, &e)),
    }
}

/// `POST /cookies/revoke-all`, after a fresh tap.
pub(crate) async fn revoke_all(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<RevokeAllForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    if !owner.use_grant(&headers, &owner.body.0.grant, CONFIRM_COOKIES_REVOKE_ALL) {
        return Ok(form_error(
            &headers,
            AppError::Bad("Confirm with your passkey to revoke every cookie.".to_owned()),
        ));
    }
    match super::blocking(store, CookieStore::revoke_all).await {
        Ok(n) => {
            tracing::warn!("every synced cookie revoked ({n} domains)");
            Ok(done(&s, &headers, "/cookies").await)
        }
        Err(e) => Ok(failed(&headers, &e)),
    }
}

/// `POST /cookies/policy`: `mode=allowlist|blocklist`. Narrowing to an allowlist is
/// instant; widening an allowlist to a blocklist takes a fresh tap's grant.
pub(crate) async fn policy(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<ModeForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    if let Err(e) = need_on(&owner.w) {
        return Ok(form_error(&headers, e));
    }
    let f = &owner.body.0;
    let mode = match f.mode.as_str() {
        "allowlist" => Mode::Allowlist,
        "blocklist" => Mode::Blocklist,
        _ => {
            return Ok(form_error(
                &headers,
                AppError::Bad("Choose Only allowed sites or All except blocked.".to_owned()),
            ));
        }
    };
    let current_mode = match super::blocking(Arc::clone(&store), CookieStore::index).await {
        Ok(idx) => idx.policy.mode,
        Err(e) => return Ok(failed(&headers, &e)),
    };
    if mode == Mode::Blocklist && current_mode != Mode::Blocklist {
        if !owner.use_grant(&headers, &f.grant, CONFIRM_COOKIES_BLOCKLIST) {
            return Ok(forbidden(
                "Confirm with your passkey to sync all sites except blocked ones.\n",
            ));
        }
        tracing::warn!("cookie policy widened to a blocklist");
    }
    match super::blocking(store, move |st| st.set_mode(mode)).await {
        Ok(()) => Ok(done(&s, &headers, "/cookies#policy").await),
        Err(e) => Ok(failed(&headers, &e)),
    }
}

/// `POST /cookies/machines/{id}/role`: `role=off|source|sink|both` (or `current` when
/// only the browser changed) and `browser`.
pub(crate) async fn role(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(id): Path<String>,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<RoleForm>>,
) -> Result<Response, AppError> {
    let store = store_of(&s)?;
    if let Err(e) = need_on(&w) {
        return Ok(form_error(&headers, e));
    }
    if !w.clients.knows(&id) {
        return Ok(form_error(&headers, AppError::NotFound));
    }
    let asked = if f.role.is_empty() {
        &f.current
    } else {
        &f.role
    };
    let Some(role) = Role::from_slug(asked) else {
        return Ok(form_error(
            &headers,
            AppError::Bad("Choose Off, Shares sign-ins, Receives sign-ins, or Both.".to_owned()),
        ));
    };
    let browser = match f.browser.as_str() {
        "" => None,
        b => match Browser::from_slug(b) {
            Some(b) => Some(b),
            None => {
                return Ok(form_error(
                    &headers,
                    AppError::Bad("That browser isn't one Mixtape reads.".to_owned()),
                ));
            }
        },
    };
    match super::blocking(store, move |st| st.set_role(&id, role, browser)).await {
        Ok(()) => Ok(done(&s, &headers, "/cookies#machines").await),
        Err(e) => Ok(failed(&headers, &e)),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::cookies::{CookieKey, SameSite};

    #[test]
    fn expiry_reads_like_people_write_it() {
        let mut m = CookieMeta {
            key: CookieKey {
                domain: "a.com".into(),
                name: "n".into(),
                path: "/".into(),
            },
            host_only: false,
            secure: true,
            http_only: false,
            same_site: SameSite::Lax,
            expires: None,
            bound_hint: false,
            source_scheme: mixtape_core::cookies::SourceScheme::Unspecified,
        };
        assert_eq!(expiry(&m, 0), ("Session".to_owned(), false));
        m.expires = Some(13 * 86_400 + 10);
        assert_eq!(expiry(&m, 0).0, "in 13 days");
        m.expires = Some(3 * 3600);
        assert_eq!(expiry(&m, 0).0, "in 3 h");
        m.expires = Some(5);
        assert_eq!(expiry(&m, 10), ("Expired".to_owned(), true));
    }

    #[test]
    fn desktop_client_id_parses_strict_ua_token_only() {
        let ua = |s: &str| {
            let mut h = HeaderMap::new();
            h.insert(
                axum::http::header::USER_AGENT,
                HeaderValue::from_str(s).unwrap(),
            );
            desktop_client_id(&h)
        };
        assert_eq!(
            ua("Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/a1b2c3d4e5f60708"),
            Some("a1b2c3d4e5f60708".to_owned())
        );
        assert_eq!(
            ua("Mozilla/5.0 MixtapeDesktop/12 MixtapeClient/c-1_ok"),
            Some("c-1_ok".to_owned())
        );
        // Must have MixtapeDesktop/2+ and a valid 1..=32 [A-Za-z0-9_-] client id.
        let too_long = format!(
            "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/{}",
            "a".repeat(33)
        );
        for bad in [
            "Mozilla/5.0",
            "Mozilla/5.0 MixtapeDesktop/2",
            "Mozilla/5.0 MixtapeDesktop/1 MixtapeClient/c-1",
            "Mozilla/5.0 MixtapeClient/c-1",
            "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/",
            "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/bad/slash",
            "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/bad;semi",
            "Mozilla/5.0 MixtapeDesktop/2 MixtapeClient/bad(paren)",
            &too_long,
        ] {
            assert_eq!(ua(bad), None, "{bad:?}");
        }
    }

    #[test]
    fn machine_hint_explains_each_blocking_state() {
        use super::super::MachineState;
        use mixtape_core::cookies::{Consent, SinkStatus, SourceStatus};

        // Off never shows a hint.
        assert!(machine_hint(&MachineState::default(), "laptop", true).is_none());

        // Missing local source consent: local desktop machine gets Share sign-ins action; remote does not.
        let m = MachineState {
            role: Role::Source,
            ..MachineState::default()
        };
        let local = machine_hint(&m, "laptop", true).unwrap();
        assert_eq!(local.command, "mxtp cookies enable --source");
        assert!(!local.warn);
        assert_eq!(
            local.desktop_action,
            Some("Share sign-ins from this machine")
        );

        let remote = machine_hint(&m, "workstation", false).unwrap();
        assert_eq!(remote.command, "mxtp cookies enable --source");
        assert!(!remote.warn);
        assert_eq!(remote.desktop_action, None);
        assert!(remote.text.contains("workstation"));
        assert!(remote.text.contains("Mixtape Desktop"));

        // Linux keyring tool missing.
        let m = MachineState {
            role: Role::Source,
            consent: Consent {
                source: true,
                sink: false,
            },
            source: Some(SourceStatus {
                no_browsers: false,
                undecryptable: 16,
                keyring_issue: Some(KeyringIssue::ToolMissing),
                read_at: Some(100),
            }),
            ..MachineState::default()
        };
        let h = machine_hint(&m, "laptop", true).unwrap();
        assert!(
            h.warn
                && h.desktop_action.is_none()
                && h.text.contains("secret-tool")
                && h.text.contains("16")
        );

        // macOS Keychain denied.
        let m = MachineState {
            source: Some(SourceStatus {
                no_browsers: false,
                undecryptable: 4,
                keyring_issue: Some(KeyringIssue::KeychainDenied),
                read_at: Some(100),
            }),
            ..m
        };
        let h = machine_hint(&m, "laptop", true).unwrap();
        assert!(h.warn && h.desktop_action.is_none() && h.text.contains("Keychain"));

        // Sink needs no local consent: browser not open -> launch hint directly; local desktop
        // gets the Open synced browser button while remote names the machine.
        let m = MachineState {
            role: Role::Sink,
            consent: Consent::default(),
            sink: Some(SinkStatus {
                browser: Browser::Chromium,
                open: false,
                injected_at: None,
                cdp_port: Some(9223),
            }),
            ..MachineState::default()
        };
        let h = machine_hint(&m, "agent-box", false).unwrap();
        assert_eq!(h.command, "mxtp cookies launch");
        assert_eq!(h.desktop_action, None);
        assert!(h.text.contains("9223") && h.text.contains("agent-box"));
        let h_local = machine_hint(&m, "agent-box", true).unwrap();
        assert_eq!(h_local.command, "mxtp cookies launch");
        assert_eq!(h_local.desktop_action, Some("Open synced browser"));

        // Sink without local consent and browser open -> quiet.
        let m = MachineState {
            sink: Some(SinkStatus {
                browser: Browser::Chromium,
                open: true,
                injected_at: Some(100),
                cdp_port: Some(9223),
            }),
            ..m
        };
        assert!(machine_hint(&m, "agent-box", true).is_none());

        // Both without local consent only asks for Source consent.
        let m = MachineState {
            role: Role::Both,
            consent: Consent::default(),
            ..MachineState::default()
        };
        let h = machine_hint(&m, "laptop", true).unwrap();
        assert_eq!(h.command, "mxtp cookies enable --source");
        assert_eq!(h.desktop_action, Some("Share sign-ins from this machine"));
    }

    #[test]
    fn identical_sink_browser_errors_deduplicate_per_card_and_across_machines() {
        use super::super::MachineState;
        use crate::clients::Clients;
        use mixtape_core::cookies::{Consent, SinkStatus};

        let tmp = tempfile::tempdir().unwrap();
        let store = Clients::open(tmp.path());
        let m1 = store.pair("box-a", "dev", None).unwrap().id;
        let one = store.list();
        let closed_sink = || MachineState {
            role: Role::Sink,
            consent: Consent::default(),
            sink: Some(SinkStatus {
                browser: Browser::Chromium,
                open: false,
                injected_at: None,
                cdp_port: Some(9223),
            }),
            ..MachineState::default()
        };

        // Single sink machine: inline hint once, without duplicating "Browser not open" in sink_line.
        let mut idx = Index::default();
        idx.machines.insert(m1, closed_sink());
        let (rows, shared) = machine_rows(&idx, &one, None);
        assert_eq!(rows.len(), 1);
        assert!(rows[0].sink_line.is_empty(), "{:?}", rows[0].sink_line);
        assert!(rows[0].hint.is_some());
        assert_eq!(shared.len(), 0);

        // Two sink machines with identical port-9223 error: consolidated into one shared hint.
        let m2 = store.pair("box-b", "dev", None).unwrap().id;
        let two = store.list();
        idx.machines.insert(m2, closed_sink());
        let (rows, shared) = machine_rows(&idx, &two, None);
        assert_eq!(rows.len(), 2);
        assert!(rows[0].hint.is_none());
        assert!(rows[1].hint.is_none());
        assert_eq!(rows[0].sink_line, "Browser not open");
        assert_eq!(rows[1].sink_line, "Browser not open");
        assert_eq!(shared.len(), 1);
        assert!(
            shared[0].text.contains("box-a, box-b"),
            "{}",
            shared[0].text
        );
        assert_eq!(shared[0].command, "mxtp cookies launch");
    }
}
