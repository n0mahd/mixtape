//! Machines page view models, client report routing (decision 0089), contact state,
//! and T3 overlay discovery tips.

use std::collections::BTreeSet;

use mixtape_core::distribution::{
    HarnessView, InstalledSkill, InstructionLink, ProblemKind, Report,
};
use mixtape_core::kernel::HarnessKind;

use super::{plural, short};

#[derive(Debug)]
pub struct HarnessLine {
    pub icon: &'static str,
    pub name: &'static str,
    /// Skills from Mixtape, in ink.
    pub skills: String,
    /// Skills outside Mixtape, in ink: not a fault (decision 0089); empty when none.
    pub skills_outside: String,
    /// Broken skill links; empty when none.
    pub skills_broken: String,
    /// `"warn"` once the machine has applied an update; normal ink before.
    pub skills_broken_class: &'static str,
    pub instructions: String,
    pub instructions_class: &'static str,
    pub hooks: String,
    pub dirs: Vec<String>,
}

/// "2 outside" or "1 broken"; empty for none.
fn extra_count<N: std::fmt::Display + Default + PartialEq + Copy>(n: N, what: &str) -> String {
    if n == N::default() {
        String::new()
    } else {
        format!("{n} {what}")
    }
}

#[derive(Debug)]
pub struct Machine {
    pub name: String,
    pub hub: bool,
    pub summary: String,
    pub harnesses: Vec<HarnessLine>,
    pub absent: Vec<&'static str>,
    /// Clients (one per OS account) paired on this machine.
    pub clients: Vec<PairedClient>,
}

/// One-time discovery tip on `/machines` when at least one paired machine has T3 Code
/// installed without the Mixtape T3 overlay enabled.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct T3OverlayTip {
    /// Human-readable machine list, e.g. `"laptop"` or `"desk and laptop"`.
    pub machines: String,
}

/// Returns a discovery tip when any paired machine reports T3 Code present without
/// `t3_overlay_enabled`. Returns `None` when no paired machine has T3 Code or every T3
/// machine already has the overlay enabled.
#[must_use]
pub fn t3_overlay_tip(clients: &[crate::clients::Client]) -> Option<T3OverlayTip> {
    let mut by_machine: std::collections::BTreeMap<String, (String, bool, bool)> =
        std::collections::BTreeMap::new();
    for c in clients {
        let Some(r) = c.report.as_ref() else {
            continue;
        };
        let has_t3 = r
            .harnesses
            .iter()
            .any(|h| h.kind == HarnessKind::T3 && h.present);
        if !has_t3 {
            continue;
        }
        let key = c.machine.to_ascii_lowercase();
        let entry = by_machine
            .entry(key)
            .or_insert_with(|| (c.machine.clone(), false, false));
        entry.1 = true;
        entry.2 |= r.t3_overlay_enabled;
    }
    let names: Vec<String> = by_machine
        .into_values()
        .filter_map(|(name, has_t3, enabled)| (has_t3 && !enabled).then_some(name))
        .collect();
    if names.is_empty() {
        return None;
    }
    let machines = match names.as_slice() {
        [one] => one.clone(),
        [a, b] => format!("{a} and {b}"),
        many => format!(
            "{}, and {}",
            many[..many.len() - 1].join(", "),
            many[many.len() - 1]
        ),
    };
    Some(T3OverlayTip { machines })
}

/// Where one line a paired machine reports belongs (decision 0089). The Machines page's
/// problem list, in problem red, means "this machine needs your attention": only what the
/// owner has to fix on that machine goes there. Every other line is either something to
/// bring in, which Home's To review lists, or a choice working as meant, which nothing does.
///
/// A line not recognised here counts as a fault: hiding a real fault is worse than showing
/// a calm line in red, and the test `machines_page_shows_only_machine_faults` names every
/// wording that isn't one.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum ClientMessage {
    /// Something to fix on that machine: a refused update, an unsynced clock, a revoked
    /// gateway token, a file it can't write, a folder of the owner's own in Mixtape's way.
    Fault,
    /// This many of Claude Code's notes in one project's memory folder there aren't in
    /// Mixtape yet (`mixtape-client` `project::adopt_notes`): To review offers Bring in.
    NotesToBringIn(usize),
    /// Not a fault and nothing to do on Machines: a hook left out where the script it wraps
    /// isn't (`desired::keep_what_runs_here`; To review's hook repairs offer the fix).
    NotAFault,
}

/// One line a paired machine reported, and where it belongs.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ReportedLine<'a> {
    pub message: ClientMessage,
    /// How many project memory folders a [`ClientMessage::NotesToBringIn`] covers.
    pub folders: usize,
    pub text: &'a str,
    /// Its kind, when the machine's mxtp sent kinds (protocol 2 and later).
    pub kind: Option<&'a ProblemKind>,
}

/// Every problem in `report`, with where it belongs: by the kind mxtp gave it when it
/// gave kinds (`problem_items`), else, for an older mxtp, by its words
/// ([`classify_client_message`]).
#[must_use]
pub fn reported_lines(report: &Report) -> Vec<ReportedLine<'_>> {
    if let Some(items) = report.typed_problems() {
        return items
            .iter()
            .map(|p| {
                let (message, folders) = match &p.kind {
                    ProblemKind::NotesToBringIn { count, folders } => {
                        (ClientMessage::NotesToBringIn(*count), *folders)
                    }
                    k if !k.is_fault() => (ClientMessage::NotAFault, 0),
                    // No kind of its own (an mxtp that predates its kind, or a fault
                    // with none): its words, as for an older build.
                    ProblemKind::Other => {
                        let m = classify_client_message(&p.text);
                        (
                            m,
                            usize::from(matches!(m, ClientMessage::NotesToBringIn(_))),
                        )
                    }
                    _ => (ClientMessage::Fault, 0),
                };
                ReportedLine {
                    message,
                    folders,
                    text: &p.text,
                    kind: Some(&p.kind),
                }
            })
            .collect();
    }
    report
        .problems
        .iter()
        .map(|text| {
            let message = classify_client_message(text);
            ReportedLine {
                message,
                folders: usize::from(matches!(message, ClientMessage::NotesToBringIn(_))),
                text,
                kind: None,
            }
        })
        .collect()
}

/// What one reported line from an older mxtp (no `problem_items`) is, read from its
/// words; see [`ClientMessage`]. A current mxtp's lines are read by their kind
/// ([`reported_lines`]).
#[must_use]
pub fn classify_client_message(text: &str) -> ClientMessage {
    if let Some(n) = pending_notes(text) {
        return ClientMessage::NotesToBringIn(n);
    }
    let hook_skipped = text.starts_with("hook ")
        && (text.contains(" skipped here: ")
            || text.contains(" skipped: ")
            || text.contains(" stays on this machine")
            || text.contains(" wasn't queued for the hub"));
    let not_yet = text.contains("isn't in Mixtape yet") || text.contains("aren't in Mixtape yet");
    // Skill, instruction, subagent, hook and MCP config conflicts belong on Home or their
    // own section, never as red machine faults on the Machines tab.
    let skill_skipped = (text.starts_with("skill ")
        || text.starts_with("command ")
        || text.starts_with("subagent "))
        && (text.contains(" skipped: ")
            || text.contains(" skipped here: ")
            || text.contains(" is in both the knowledge repo and the public skills repo"));
    let shadowed = text.contains(" has its own skill ")
        && text.ends_with("the global skill of that name isn't linked there");
    let unmanaged_link = text.contains(" links to ")
        && text.ends_with(", which Mixtape doesn't manage, so it was left alone");
    let own_folder = text.contains(" is your own folder or file, so Mixtape didn't link ");
    let unmanaged_file = text.ends_with(" isn't a file Mixtape made, so it was left alone");
    let own_instructions = text.contains(" has text that isn't in the global instructions");
    let mcp_notice = (text.starts_with("MCP server ")
        && (text.contains(" is set up by hand in ")
            || text.contains(" isn't set up on this machine")
            || text.contains(" skipped: ")
            || text.contains(" refused: ")))
        || text.contains(" is also set up by hand in ");
    if hook_skipped
        || not_yet
        || skill_skipped
        || shadowed
        || unmanaged_link
        || own_folder
        || unmanaged_file
        || own_instructions
        || mcp_notice
    {
        return ClientMessage::NotAFault;
    }
    ClientMessage::Fault
}

/// The count in "1 note in <folder> isn't in Mixtape yet, …" or "5 notes in <folder> aren't
/// in Mixtape yet, …".
fn pending_notes(text: &str) -> Option<usize> {
    let (n, rest) = text.split_once(' ')?;
    let n: usize = n.parse().ok()?;
    let known = rest.starts_with("note in ") && rest.contains(" isn't in Mixtape yet")
        || rest.starts_with("notes in ") && rest.contains(" aren't in Mixtape yet");
    known.then_some(n)
}

/// One fault a paired machine reported, on the Machines page in problem red: a few words
/// to scan, and the sentence mxtp wrote behind them for whoever opens it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ClientNote {
    /// The fault in a few words, the only part shown until it is opened.
    pub headline: String,
    /// The sentence mxtp wrote.
    pub text: String,
    /// The headline is the whole sentence, so there is nothing to open.
    pub whole: bool,
}

impl ClientNote {
    pub(super) fn fault(text: String, kind: Option<&ProblemKind>) -> Self {
        let (headline, whole) = headline(kind, &text);
        Self {
            headline,
            text,
            whole,
        }
    }

    /// What the line opens to: mxtp's sentence.
    #[must_use]
    pub fn detail(&self) -> String {
        let mut chars = self.text.chars();
        let mut out: String = chars
            .next()
            .map_or_else(String::new, |c| c.to_uppercase().chain(chars).collect());
        if !out.ends_with(['.', '!', '?']) {
            out.push('.');
        }
        out
    }
}

/// A fault in a few words, and whether they are the whole sentence: by its kind when
/// mxtp gave one that says enough, else the sentence's first clause, with home
/// folders written `~`.
fn headline(kind: Option<&ProblemKind>, text: &str) -> (String, bool) {
    let by_kind = match kind {
        Some(ProblemKind::BuildRefused) => Some("Didn't take the hub's mxtp build".to_owned()),
        Some(ProblemKind::BuildRolledBack) => Some("New mxtp build failed here".to_owned()),
        Some(ProblemKind::HubUnreachable { cause }) => {
            Some(format!("Can't reach the hub ({})", cause.label()))
        }
        _ => None,
    };
    if let Some(words) = by_kind {
        return (words, false);
    }
    let short = home_as_tilde(text);
    let whole = short.chars().count() <= HEADLINE_FITS;
    let first = if whole {
        short.as_str()
    } else {
        // The earliest break that leaves a clause worth reading on its own.
        [", so ", "; ", ": ", " ("]
            .iter()
            .filter_map(|sep| short.find(sep))
            .filter(|&at| at >= 12)
            .min()
            .map_or(short.as_str(), |at| &short[..at])
    };
    let mut chars = first.chars();
    let words = chars.next().map_or_else(String::new, |c| {
        c.to_uppercase().chain(chars).collect::<String>()
    });
    (words, whole)
}

/// A headline this long or shorter is the whole sentence.
const HEADLINE_FITS: usize = 64;

/// `text` with each `/home/<user>/` or `/Users/<user>/` written `~/`.
fn home_as_tilde(text: &str) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(at) = ["/home/", "/Users/"]
        .iter()
        .filter_map(|p| rest.find(p).map(|i| (i, p.len())))
        .min()
    {
        let (i, len) = at;
        let after = &rest[i + len..];
        match after.find('/') {
            Some(slash) if slash > 0 && !after[..slash].contains(char::is_whitespace) => {
                out.push_str(&rest[..i]);
                out.push('~');
                rest = &after[slash..];
            }
            _ => {
                out.push_str(&rest[..i + len]);
                rest = after;
            }
        }
    }
    out.push_str(rest);
    out
}

#[derive(Debug)]
pub struct PairedClient {
    pub id: String,
    pub user: String,
    /// "Update 4, up to date · seen just now", "… · asleep or offline for 3 h" or
    /// "… · can't reach the hub (TLS) · last seen 3 h ago".
    pub status: String,
    /// The mxtp it runs, in muted words ("mxtp 0.1.0"); empty when unknown.
    pub version: String,
    /// When a machine that's behind will catch up; empty when it's up to date.
    pub next: &'static str,
    pub class: &'static str,
    /// What it reported that needs fixing there; only faults ([`ClientMessage::Fault`]).
    pub problems: Vec<ClientNote>,
    /// One line saying mxtp kept files edited on this machine in its copies; empty when
    /// it holds none.
    pub kept_edits: String,
    /// It has sent at least one report (paired but silent doesn't count as reporting).
    pub reporting: bool,
    /// Its MCP gateway token, in words; filled in by the Machines page.
    pub gateway: String,
    /// It holds a live gateway token, which can be revoked.
    pub gateway_live: bool,
    /// True when the machine is behind, asleep/offline, never seen, or has sync faults, so
    /// showing a quick `mxtp run` copy command helps the owner trigger an immediate pass.
    pub suggest_run: bool,
}

/// The hub itself, from a live look at its own harness folders.
fn hub_machine(harnesses: &[HarnessView], hub: &str, applied: bool) -> Machine {
    let mut lines = Vec::new();
    let mut absent = Vec::new();
    let mut all_outside: BTreeSet<&str> = BTreeSet::new();
    for k in HarnessKind::agents() {
        let Some(h) = harnesses.iter().find(|h| h.kind == k) else {
            continue;
        };
        if !h.present {
            absent.push(short(k));
            continue;
        }
        let entries: Vec<&InstalledSkill> = h.skill_dirs.iter().flat_map(|d| &d.entries).collect();
        let from: BTreeSet<&str> = entries
            .iter()
            .filter(|e| matches!(e, InstalledSkill::FromMixtape { .. }))
            .map(|e| e.name())
            .collect();
        let outside: BTreeSet<&str> = entries
            .iter()
            .filter(|e| matches!(e, InstalledSkill::Outside { .. }))
            .map(|e| e.name())
            .collect();
        all_outside.extend(outside.iter().copied());
        let broken = entries
            .iter()
            .filter(|e| matches!(e, InstalledSkill::Broken { .. }))
            .count();
        let (instructions, instructions_class) = match h.instructions.first().map(|i| &i.link) {
            Some(InstructionLink::Linked) => ("Global AGENTS.md linked".to_owned(), "ok"),
            Some(InstructionLink::Imports) => ("Global AGENTS.md imported".to_owned(), "ok"),
            Some(InstructionLink::Separate) => (
                "Own instructions file".to_owned(),
                if applied { "warn" } else { "" },
            ),
            Some(InstructionLink::Missing) => (
                "No global instructions".to_owned(),
                if applied { "warn" } else { "" },
            ),
            None => ("No global file".to_owned(), ""),
        };
        lines.push(HarnessLine {
            icon: crate::assets::agent_mark(k),
            name: short(k),
            skills: plural(from.len(), "skill from Mixtape", "skills from Mixtape"),
            skills_outside: extra_count(outside.len(), "outside"),
            skills_broken: extra_count(broken, "broken"),
            skills_broken_class: if applied { "warn" } else { "" },
            instructions,
            instructions_class,
            hooks: match h.hooks.len() {
                0 => String::new(),
                1 => "1 hook".to_owned(),
                n => format!("{n} hooks"),
            },
            dirs: h
                .skill_dirs
                .iter()
                .filter(|d| d.exists)
                .map(|d| d.path.clone())
                .chain(h.instructions.iter().map(|i| i.path.clone()))
                .chain(h.hook_config.iter().cloned())
                .collect(),
        });
    }
    let outside_total = all_outside.len();
    Machine {
        name: hub.to_owned(),
        hub: true,
        summary: format!(
            "{}{}",
            plural(lines.len(), "agent", "agents"),
            if outside_total > 0 {
                format!(
                    " · {}",
                    plural(
                        outside_total,
                        "skill outside Mixtape",
                        "skills outside Mixtape"
                    )
                )
            } else {
                String::new()
            }
        ),
        harnesses: lines,
        absent,
        clients: Vec::new(),
    }
}

#[must_use]
pub fn machines(
    harnesses: &[HarnessView],
    hub: &str,
    others: &[String],
    clients: &[crate::clients::Client],
    (latest, unsigned_builds): (Option<u64>, bool),
) -> Vec<Machine> {
    let hub_applied = clients
        .iter()
        .filter(|c| c.machine.eq_ignore_ascii_case(hub))
        .any(|c| c.report.as_ref().and_then(|r| r.release).is_some());
    let mut out = vec![hub_machine(harnesses, hub, hub_applied)];
    // Other machines: the tracked names plus any machine a client paired from.
    let mut names: Vec<String> = others
        .iter()
        .filter(|m| !m.eq_ignore_ascii_case(hub))
        .cloned()
        .collect();
    for c in clients {
        if !c.machine.eq_ignore_ascii_case(hub)
            && !names.iter().any(|n| n.eq_ignore_ascii_case(&c.machine))
        {
            names.push(c.machine.clone());
        }
    }
    out.extend(names.into_iter().map(|name| Machine {
        summary: String::new(),
        harnesses: Vec::new(),
        absent: Vec::new(),
        clients: Vec::new(),
        hub: false,
        name,
    }));
    for m in &mut out {
        m.clients = clients
            .iter()
            .filter(|c| c.machine.eq_ignore_ascii_case(&m.name))
            .map(|c| paired(c, latest, unsigned_builds))
            .collect();
        if !m.hub {
            if let Some(report) = clients
                .iter()
                .filter(|c| c.machine.eq_ignore_ascii_case(&m.name))
                .find_map(|c| c.report.as_ref())
            {
                let applied = report.release.is_some();
                m.harnesses = report
                    .harnesses
                    .iter()
                    .filter(|h| h.present && !h.kind.is_host())
                    .map(|h| report_line(h, applied))
                    .collect();
            }
            m.summary = if m.clients.is_empty() {
                "Not paired yet".to_owned()
            } else {
                format!("{} paired", m.clients.len())
            };
        }
    }
    out
}

pub(crate) fn ago(secs: u64) -> String {
    let now = crate::clients::now();
    match now.saturating_sub(secs) {
        s if s < 90 => "just now".to_owned(),
        s if s < 90 * 60 => format!("{} min ago", s / 60),
        s if s < 36 * 3600 => format!("{} h ago", s / 3600),
        s => format!("{} days ago", s / 86_400),
    }
}

/// A machine quiet for longer than this (mxtp checks every minute) isn't checking in.
const QUIET_AFTER: u64 = 5 * 60;

/// "12 min", "3 h", "2 days": how long a machine has been quiet.
fn for_how_long(secs: u64) -> String {
    match secs {
        s if s < 90 * 60 => format!("{} min", (s / 60).max(1)),
        s if s < 36 * 3600 => format!("{} h", s / 3600),
        s => format!("{} days", s / 86_400),
    }
}

/// Whether a machine is in touch, in words, and the class to show them in. Only what the
/// hub was told: a machine quiet with nothing wrong on record is asleep or offline (calm);
/// one whose last report says it had only just got through again after failing to reach
/// the hub is most likely failing the same way, which is a fault on that machine.
fn contact(c: &crate::clients::Client, now: u64) -> Option<(String, &'static str)> {
    let seen = c.last_seen?;
    let quiet = now.saturating_sub(seen);
    if quiet < QUIET_AFTER {
        return None;
    }
    let failing = c.report.as_ref().and_then(|r| r.last_contact_error);
    Some(match failing {
        Some(e) => (
            format!(
                "can't reach the hub ({}) · last seen {}",
                e.kind.label(),
                ago(seen)
            ),
            "warn",
        ),
        None => (
            format!("asleep or offline for {}", for_how_long(quiet)),
            "muted",
        ),
    })
}

/// "mxtp 0.1.0", "mxtp 0.0.9 (older)" or "mxtp (older build)"; empty for a
/// machine that has never been in touch.
fn version_line(c: &crate::clients::Client) -> String {
    let older = if c.needs_newer_client() {
        " (older)"
    } else {
        ""
    };
    match (&c.client_version, c.last_seen) {
        (Some(v), _) => format!("mxtp {v}{older}"),
        (None, Some(_)) => "mxtp (older build)".to_owned(),
        (None, None) => String::new(),
    }
}

/// `unsigned_builds`: the hub's `dist` holds an mxtp build the latest update doesn't
/// name ([`crate::distribute::builds_waiting`]), which every machine refuses until the
/// owner's passkey signs it; that is the owner's next Send, not a fault on the machine.
pub(super) fn paired(
    c: &crate::clients::Client,
    latest: Option<u64>,
    unsigned_builds: bool,
) -> PairedClient {
    let now = crate::clients::now();
    let applied = c.report.as_ref().and_then(|r| r.release);
    let (status, class) = match (applied, latest) {
        (_, None) => ("No update yet".to_owned(), "muted"),
        (Some(a), Some(l)) if a >= l => (format!("Update {a}, up to date"), "ok"),
        (Some(a), Some(l)) => (format!("Update {a}, {} behind", l - a), "warn"),
        (None, Some(_)) => ("Hasn't applied an update".to_owned(), "warn"),
    };
    let (seen, class) = match (contact(c, now), c.last_seen) {
        (Some((words, class)), _) => (words, class),
        (None, Some(t)) => (format!("seen {}", ago(t)), class),
        (None, None) => ("never seen".to_owned(), class),
    };
    let behind = latest.is_some_and(|l| applied.is_none_or(|a| a < l));
    let checking = c
        .last_seen
        .is_some_and(|t| now.saturating_sub(t) < QUIET_AFTER);
    let lines = c.report.as_ref().map_or_else(Vec::new, reported_lines);
    // mxtp refuses an update signed by background sync's delegation when it carries
    // more than routine changes for this machine (it missed an owner-signed update, or is
    // newly paired), the delegation has expired, or the clock can't judge it; it says so in
    // its report and waits for one the passkey signs. An older mxtp says it only in
    // words.
    let needs_tap = lines.iter().any(|l| match l.kind {
        Some(k) => matches!(
            k,
            ProblemKind::DelegationRefused | ProblemKind::ClockUntrusted
        ),
        None => {
            l.text.starts_with("refused update ")
                && (l.text.contains("passkey") || l.text.contains("delegat"))
        }
    });
    let waits_for_build =
        |l: &ReportedLine| unsigned_builds && matches!(l.kind, Some(ProblemKind::BuildRefused));
    let next = match (behind, needs_tap, checking) {
        (false, ..) if lines.iter().any(waits_for_build) => {
            "Gets the new mxtp build with your next passkey-signed update"
        }
        (false, ..) => "",
        (true, true, _) => "Needs an update signed with your passkey: Send update in Settings",
        (true, false, true) => "Applies at the next check, within a minute",
        (true, false, false) => "Applies when this machine next checks in",
    };
    let problems: Vec<ClientNote> = lines
        .iter()
        .filter(|l| l.message == ClientMessage::Fault && !waits_for_build(l))
        .map(|l| ClientNote::fault(l.text.to_owned(), l.kind))
        .collect();
    let suggest_run = behind || !checking || !problems.is_empty();
    PairedClient {
        id: c.id.clone(),
        user: c.user.clone(),
        status: format!("{status} · {seen}"),
        version: version_line(c),
        next,
        class,
        problems,
        kept_edits: c
            .report
            .as_ref()
            .map_or_else(String::new, |r| kept_edits_line(&r.kept_edits)),
        reporting: c.report.is_some(),
        gateway: String::new(),
        gateway_live: false,
        suggest_run,
    }
}

/// "Kept 2 local edits" (files edited on this machine in Mixtape's copies, which mxtp
/// keeps in ~/.local/state/mixtape-client/replaced), or nothing when mxtp holds none.
fn kept_edits_line(kept: &[mixtape_core::distribution::KeptCopy]) -> String {
    let n = kept.len();
    if n == 0 {
        return String::new();
    }
    let many = if n >= mixtape_core::distribution::MAX_KEPT_EDITS {
        " or more"
    } else {
        ""
    };
    format!(
        "Kept {n}{many} local {}",
        if n == 1 { "edit" } else { "edits" }
    )
}

pub(super) fn report_line(
    h: &mixtape_core::distribution::HarnessReport,
    applied: bool,
) -> HarnessLine {
    let has_home_instructions = mixtape_harness::layouts()
        .iter()
        .find(|l| l.kind == h.kind)
        .is_some_and(|l| !l.instruction_files.is_empty());
    let (instructions, instructions_class) = match h.instructions.as_str() {
        "linked" => ("Global AGENTS.md linked".to_owned(), "ok"),
        "imports" => ("Global AGENTS.md imported".to_owned(), "ok"),
        "separate" => (
            "Own instructions file".to_owned(),
            if applied { "warn" } else { "" },
        ),
        "none" => ("No global file".to_owned(), ""),
        _ if !has_home_instructions => ("No global file".to_owned(), ""),
        _ => (
            "No global instructions".to_owned(),
            if applied { "warn" } else { "" },
        ),
    };
    HarnessLine {
        icon: crate::assets::agent_mark(h.kind),
        name: short(h.kind),
        skills: match h.skills_from_mixtape {
            1 => "1 skill from Mixtape".to_owned(),
            n => format!("{n} skills from Mixtape"),
        },
        skills_outside: extra_count(h.skills_outside, "outside"),
        skills_broken: extra_count(h.broken, "broken"),
        skills_broken_class: if applied { "warn" } else { "" },
        instructions,
        instructions_class,
        hooks: [
            (h.hooks_managed, "hook", "hooks"),
            (h.agents_from_mixtape, "subagent", "subagents"),
            (h.mcp_from_mixtape, "MCP", "MCP"),
        ]
        .into_iter()
        .filter_map(|(n, one, many)| match n {
            0 => None,
            1 => Some(format!("1 {one}")),
            n => Some(format!("{n} {many}")),
        })
        .collect::<Vec<_>>()
        .join(" · "),
        dirs: Vec::new(),
    }
}
