//! Instructions list, detail, per-agent switches, byte/line size readouts, own-file rows,
//! and Claude AGENTS.md option views.

use std::collections::BTreeMap;

use mixtape_core::catalog::placement::{
    InstructionBridgeKind, ProjectInstructionRule, bridge_for_project_instruction,
};
use mixtape_core::catalog::{ClaudeAgentsMd, PLACEMENTS_FILE};
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_harness::instructions::claude_choice;
use mixtape_harness::readers::{Access, HomeFile, Why, home_access, project_access, readers_of};

use super::page::{Choice, ViewScope};
use super::risk::Risk;
use super::{
    AgentMark, AgentState, Snapshot, join_names, marks, memory_names, present_agents, roman, short,
};
use crate::instructions_manage::{InstructionFacts, PROJECT_FILES, ProjectFacts};
use crate::markdown;

/// Threshold above which an instruction file gets a subtle warm size emphasis (16 KB).
const SIZE_WARN_BYTES: usize = 16 * 1024;
/// Threshold approaching Codex's 32 KB default cap (24 KB).
const CODEX_APPROACH_BYTES: usize = 24 * 1024;
/// Codex's default 32 KB instruction cap.
const CODEX_CAP_BYTES: usize = 32 * 1024;

/// Formats a byte count into a compact monospace readout (`480 B`, `2.4 KB`, `18.6 KB`, `1.2 MB`).
#[must_use]
pub fn format_bytes(bytes: usize) -> String {
    if bytes < 1024 {
        format!("{bytes} B")
    } else if bytes < 1024 * 1024 {
        let tenths = (bytes * 10 + 512) / 1024;
        if tenths >= 1000 {
            format!("{} KB", (tenths + 5) / 10)
        } else {
            format!("{}.{} KB", tenths / 10, tenths % 10)
        }
    } else {
        let tenths = (bytes * 10 + 512 * 1024) / (1024 * 1024);
        format!("{}.{} MB", tenths / 10, tenths % 10)
    }
}

/// Formats an exact byte count with thousands separators (`2,418`).
#[must_use]
pub fn format_exact_bytes(bytes: usize) -> String {
    let digits = bytes.to_string();
    let mut out = String::with_capacity(digits.len() + digits.len() / 3);
    for (i, ch) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i).is_multiple_of(3) {
            out.push(',');
        }
        out.push(ch);
    }
    out
}

#[derive(Debug, Clone)]
struct SizeReadout {
    bytes: usize,
    lines: usize,
    label: String,
    title: String,
    summary: String,
    warn: bool,
    hint: String,
}

fn size_readout(text: &str) -> SizeReadout {
    let bytes = text.len();
    let lines = lines_of(text);
    let label = format_bytes(bytes);
    let exact = format_exact_bytes(bytes);
    let line_word = if lines == 1 { "line" } else { "lines" };
    let hint = if bytes >= CODEX_CAP_BYTES {
        "Exceeds Codex's 32 KB default cap — consider pruning".to_owned()
    } else if bytes >= CODEX_APPROACH_BYTES {
        "Approaching Codex's 32 KB limit — consider pruning".to_owned()
    } else if bytes >= SIZE_WARN_BYTES {
        "Large instruction file — consider pruning".to_owned()
    } else {
        String::new()
    };
    let title = if hint.is_empty() {
        format!("{exact} bytes · {lines} {line_word}")
    } else {
        format!("{exact} bytes · {lines} {line_word} — {hint}")
    };
    let summary = if bytes < 1024 {
        format!("{label} · {lines} {line_word}")
    } else {
        format!("{label} · {exact} bytes · {lines} {line_word}")
    };
    SizeReadout {
        bytes,
        lines,
        label,
        title,
        summary,
        warn: bytes >= SIZE_WARN_BYTES,
        hint,
    }
}

/// One installed agent's interactive switch row for an instruction file.
#[derive(Debug, Clone)]
pub struct InstructionSwitch {
    pub id: &'static str,
    pub name: &'static str,
    pub icon: &'static str,
    pub on: bool,
    /// Value posted by the switch (`"on"` or `"off"`).
    pub next_mode: &'static str,
    /// When locked (native reader, shared bridge, or unavailable like Cursor on Global),
    /// explains why behind an `(i)` popover.
    pub locked: Option<String>,
    /// Concise status line shown beside/under the switch.
    pub state: String,
    /// CSS tone: `"ok"`, `"warn"`, or `"muted"`.
    pub class: &'static str,
    /// Unread and not yet muted: offers a 1-click `Ignore` button (`mode=off`).
    pub can_silence: bool,
    /// Optional quiet subtitle describing what turning ON creates locally.
    pub bridge_hint: Option<String>,
}

/// Interactive per-agent switches + collapsible uninstalled list for one instruction file.
#[derive(Debug, Clone)]
pub struct InstructionPlace {
    /// Safe DOM identifier (`global--AGENTS-md`, `shop--CLAUDE-md`).
    pub dom: String,
    /// POST target (`/instructions/{scope}/{file}/agents`).
    pub action: String,
    pub file_name: String,
    pub switches: Vec<InstructionSwitch>,
    pub uninstalled: Vec<AgentState>,
    /// Set when `placements.toml` is invalid and switches are paused.
    pub problem: Option<String>,
    /// Return URL for non-JS POST fallback.
    pub back: String,
    /// Sign-in URL returning to this file.
    pub signin: String,
}

#[derive(Debug)]
pub struct InstructionRow {
    pub name: String,
    pub dom: String,
    /// Shown on the row when viewing `All` scope (`"Global"` or the project name); empty otherwise.
    pub scope_label: String,
    pub href: String,
    pub editable: bool,
    pub marks: Vec<AgentMark>,
    pub flag: String,
    pub lines: usize,
    pub bytes: usize,
    pub size_label: String,
    pub size_title: String,
    pub size_warn: bool,
    /// What the content scanner found; empty when nothing.
    pub risk: Risk,
    pub place: InstructionPlace,
}

/// A link to a change, such as "Make it AGENTS.md".
#[derive(Debug, Clone)]
pub struct ActionLink {
    pub label: String,
    pub href: String,
}

#[derive(Debug)]
pub struct InstructionSection {
    pub num: String,
    pub title: String,
    pub rows: Vec<InstructionRow>,
    pub empty: &'static str,
    pub actions: Vec<ActionLink>,
}

/// An agent whose home file is its own, not Global.
#[derive(Debug)]
pub struct OwnRow {
    pub key: String,
    pub icon: &'static str,
    pub agent: &'static str,
    pub agent_id: &'static str,
    pub shown: String,
    pub note: String,
    pub lines: usize,
    pub href: String,
}

/// An agent's own home instruction file reported on another paired machine.
#[derive(Debug, Clone)]
pub struct RemoteOwnRow {
    pub machine: String,
    pub key: String,
    /// Machine-qualified key recorded in `[keep]` (`instruction:<machine_lower>:<shown>`).
    pub keep_key: String,
    pub icon: &'static str,
    pub agent: &'static str,
    pub agent_id: &'static str,
    pub shown: String,
    pub size_label: String,
    pub imports_global: bool,
    /// `new`, `same`, `pending`, or `blocked`.
    pub state: &'static str,
    pub note: String,
    pub has_secret: bool,
    /// Waiting `Kind::Instruction` proposal id on the hub, when staged.
    pub proposal_id: String,
}

/// Claude Code's AGENTS.md option.
#[derive(Debug, Clone)]
pub struct ClaudeOption {
    pub num: String,
    pub choices: Vec<Choice>,
    /// What this machine's settings say, when it differs from the owner's choice.
    pub note: String,
    /// Whether the effective choice is already `alongside`.
    pub effective_alongside: bool,
    /// Return URL for non-JS form fallback.
    pub back: String,
}

#[derive(Debug)]
pub struct InstructionsList {
    pub sections: Vec<InstructionSection>,
    pub own_num: String,
    pub own: Vec<OwnRow>,
    pub remote_own: Vec<RemoteOwnRow>,
    pub proposals: crate::proposal_review::FromMachines,
    pub kept: usize,
    pub importable: usize,
    pub claude: Option<ClaudeOption>,
    pub files: usize,
}

fn lines_of(text: &str) -> usize {
    text.lines().count()
}

fn dom_id(scope: &str, file: &str) -> String {
    let clean_file: String = file
        .chars()
        .map(|c| {
            if c.is_ascii_alphanumeric() || c == '-' {
                c
            } else {
                '-'
            }
        })
        .collect();
    format!("{scope}--{clean_file}")
}

fn placements_problem(snap: &Snapshot) -> Option<String> {
    snap.catalog
        .placements_error
        .as_ref()
        .map(|e| format!("Switches are off until {PLACEMENTS_FILE} is fixed: {e}."))
}

fn bridge_hint_text(bridge: &InstructionBridgeKind) -> String {
    match bridge {
        InstructionBridgeKind::Symlink { link_name, target } => {
            format!("Local git-excluded {link_name} → {target}")
        }
        InstructionBridgeKind::ClaudeImport {
            file_name,
            import_target,
        } => format!("Local git-excluded {file_name} (@{import_target})"),
    }
}

fn no_bridge_reason(k: HarnessKind, file: &str, access: &Access) -> String {
    match access {
        Access::None(Why::Ignored) => format!(
            "{} skips git-ignored files, so a local git-excluded bridge won't be read. Rename to AGENTS.md or commit a file instead.",
            short(k)
        ),
        Access::None(Why::Earlier(other)) => format!(
            "{} reads {other} before {file} in this repository.",
            short(k)
        ),
        _ if k == HarnessKind::Grok => format!(
            "{} skips git-ignored files, so Mixtape can't place a local git-excluded bridge for it. Consider Make it AGENTS.md.",
            short(k)
        ),
        _ => format!(
            "Mixtape has no local git-excluded bridge for {} to read {file}.",
            short(k)
        ),
    }
}

/// How each present agent reaches a project file, given this machine's facts.
fn project_reach(
    present: &[HarnessKind],
    facts: &ProjectFacts,
    name: &str,
    setting: ClaudeAgentsMd,
) -> Vec<(HarnessKind, Access)> {
    present
        .iter()
        .map(|&k| (k, project_access(k, name, &facts.present, setting)))
        .collect()
}

/// How each present agent reaches Global on this machine.
fn global_reach(present: &[HarnessKind], facts: &InstructionFacts) -> Vec<(HarnessKind, Access)> {
    present
        .iter()
        .map(|&k| {
            let files = facts
                .homes
                .get(&k)
                .map_or_else(BTreeMap::new, |h| h.files.clone());
            (k, home_access(k, &files))
        })
        .collect()
}

/// Builds the interactive switches for Global `AGENTS.md`.
fn build_global_place(
    snap: &Snapshot,
    present: &[HarnessKind],
    reach: &[(HarnessKind, Access)],
    facts: &InstructionFacts,
    file: &str,
    back: String,
) -> InstructionPlace {
    let mut switches = Vec::new();
    let mut uninstalled = Vec::new();
    for k in HarnessKind::agents() {
        let is_present = present.contains(&k);
        if !is_present {
            uninstalled.push(AgentState {
                icon: crate::assets::agent_mark(k),
                name: short(k),
                state: "not set up here".to_owned(),
                class: "muted",
            });
            continue;
        }
        let agent_home = facts.homes.get(&k).cloned().unwrap_or_default();
        let access = reach
            .iter()
            .find(|(r, _)| *r == k)
            .map_or(Access::None(Why::NoFiles), |(_, a)| a.clone());
        let has_home = readers_of(k).and_then(|r| r.home).is_some();
        if !has_home {
            switches.push(InstructionSwitch {
                id: k.id(),
                name: short(k),
                icon: crate::assets::agent_mark(k),
                on: false,
                next_mode: "on",
                locked: Some(format!(
                    "{} has no global instructions file (uses editor settings).",
                    short(k)
                )),
                state: crate::instructions_manage::home_words(&access, &agent_home),
                class: "muted",
                can_silence: false,
                bridge_hint: None,
            });
            continue;
        }
        let opted_out = snap.catalog.placements.instruction_global_off(k);
        if opted_out {
            switches.push(InstructionSwitch {
                id: k.id(),
                name: short(k),
                icon: crate::assets::agent_mark(k),
                on: false,
                next_mode: "on",
                locked: None,
                state: "off (opted out of Global)".to_owned(),
                class: "muted",
                can_silence: false,
                bridge_hint: None,
            });
        } else {
            let state = crate::instructions_manage::home_words(&access, &agent_home);
            switches.push(InstructionSwitch {
                id: k.id(),
                name: short(k),
                icon: crate::assets::agent_mark(k),
                on: true,
                next_mode: "off",
                locked: None,
                state,
                class: if access.reads() { "ok" } else { "warn" },
                can_silence: false,
                bridge_hint: None,
            });
        }
    }
    InstructionPlace {
        dom: dom_id("global", file),
        action: format!("/instructions/global/{file}/agents"),
        file_name: file.to_owned(),
        switches,
        uninstalled,
        problem: placements_problem(snap),
        signin: crate::auth::signin_href(&back),
        back,
    }
}

/// Which agents in `rule.bridge` own a bridge writing `output_file` for `file`.
fn bridge_owners_for_output(
    rule: Option<&ProjectInstructionRule>,
    file: &str,
    output_file: &str,
) -> Vec<HarnessKind> {
    let Some(rule) = rule else {
        return Vec::new();
    };
    rule.bridge
        .iter()
        .copied()
        .filter(|&h| {
            bridge_for_project_instruction(file, h).is_some_and(|b| b.output_file() == output_file)
        })
        .collect()
}

fn native_locked_reason(name: &str, file: &str, access: &Access) -> String {
    match access {
        Access::Setting => format!(
            "{name} reads {file} via its global 'Claude reads AGENTS.md' setting (change it below)."
        ),
        Access::Direct => format!(
            "{name} reads {file} natively from the repo root, so Mixtape can't turn it off without renaming or deleting {file}."
        ),
        Access::Link(via) => {
            format!("{name} reads {file} through the repository's own {via} link.")
        }
        Access::Import(via) => format!("{name} reads {file} through {via}'s import."),
        Access::None(_) => unreachable!(),
    }
}

fn bridge_occupied(pf: &ProjectFacts, bridge: &InstructionBridgeKind) -> bool {
    let out = bridge.output_file();
    pf.present.contains_key(out) && !pf.mixtape_bridges.contains(out)
}

fn occupied_target_reason(out: &str) -> String {
    format!(
        "{out} already exists in this repository, so Mixtape won't overwrite it with a local bridge."
    )
}

fn bridged_state_label(
    via_mixtape_bridge: Option<&str>,
    bridge_opt: Option<&InstructionBridgeKind>,
) -> String {
    match via_mixtape_bridge {
        Some(via) => format!("reads via Mixtape's local git-excluded {via} bridge"),
        None => match bridge_opt.map(InstructionBridgeKind::output_file) {
            Some(via) => format!("bridged via local git-excluded {via} (syncs on next pass)"),
            None => "reads via Mixtape bridge".to_owned(),
        },
    }
}

fn project_agent_switch(
    k: HarnessKind,
    file: &str,
    access: &Access,
    rule: Option<&ProjectInstructionRule>,
    pf: &ProjectFacts,
) -> InstructionSwitch {
    let icon = crate::assets::agent_mark(k);
    let name = short(k);
    let is_off = rule.is_some_and(|r| r.off.contains(&k));
    let is_bridged = rule.is_some_and(|r| r.bridge.contains(&k));
    let bridge_opt = bridge_for_project_instruction(file, k);
    let occupied_out = bridge_opt
        .as_ref()
        .filter(|b| bridge_occupied(pf, b))
        .map(InstructionBridgeKind::output_file);
    let via_mixtape_bridge = match access {
        Access::Link(via) | Access::Import(via) if pf.mixtape_bridges.contains(via) => {
            Some(via.clone())
        }
        _ => None,
    };
    let make = |on, locked, state, class, can_silence, bridge_hint| InstructionSwitch {
        id: k.id(),
        name,
        icon,
        on,
        next_mode: if on { "off" } else { "on" },
        locked,
        state,
        class,
        can_silence,
        bridge_hint,
    };

    if is_bridged {
        if let Some(out) = occupied_out.filter(|_| via_mixtape_bridge.is_none()) {
            if !access.reads() {
                return make(
                    false,
                    Some(occupied_target_reason(out)),
                    format!("{out} already exists here; local bridge skipped"),
                    "warn",
                    true,
                    None,
                );
            }
        } else {
            let state = bridged_state_label(via_mixtape_bridge.as_deref(), bridge_opt.as_ref());
            return make(true, None, state, "ok", false, None);
        }
    }

    if let Some(via) = via_mixtape_bridge {
        let owners = bridge_owners_for_output(rule, file, &via);
        let locked = if owners.is_empty() {
            format!("Reads via Mixtape's local git-excluded {via} bridge.")
        } else {
            format!(
                "Reads via Mixtape's local git-excluded {via} bridge (enabled for {}). Turn off {} to remove {via}.",
                join_names(&owners),
                join_names(&owners)
            )
        };
        return make(
            true,
            Some(locked),
            format!("reads via Mixtape's local git-excluded {via} bridge"),
            "ok",
            false,
            None,
        );
    }

    if access.reads() {
        return make(
            true,
            Some(native_locked_reason(name, file, access)),
            crate::instructions_manage::project_words(access, file),
            "ok",
            false,
            None,
        );
    }

    let locked = occupied_out.map(occupied_target_reason).or_else(|| {
        bridge_opt
            .is_none()
            .then(|| no_bridge_reason(k, file, access))
    });
    let hint = occupied_out
        .is_none()
        .then(|| bridge_opt.as_ref().map(bridge_hint_text))
        .flatten();
    if is_off {
        make(false, locked, "Off".to_owned(), "muted", false, hint)
    } else {
        make(
            false,
            locked,
            crate::instructions_manage::project_words(access, file),
            "warn",
            true,
            hint,
        )
    }
}

/// Builds the interactive switches for a project instruction file.
fn build_project_place(
    snap: &Snapshot,
    project: &Slug,
    present: &[HarnessKind],
    reach: &[(HarnessKind, Access)],
    pf: &ProjectFacts,
    file: &str,
    back: String,
) -> InstructionPlace {
    let rule = snap
        .catalog
        .placements
        .project_instruction_rule(project.as_str(), file);
    let mut switches = Vec::new();
    let mut uninstalled = Vec::new();
    for k in HarnessKind::agents() {
        if !present.contains(&k) {
            uninstalled.push(AgentState {
                icon: crate::assets::agent_mark(k),
                name: short(k),
                state: "not set up here".to_owned(),
                class: "muted",
            });
            continue;
        }
        let access = reach
            .iter()
            .find(|(r, _)| *r == k)
            .map_or(Access::None(Why::NoFiles), |(_, a)| a.clone());
        switches.push(project_agent_switch(k, file, &access, rule, pf));
    }
    InstructionPlace {
        dom: dom_id(project.as_str(), file),
        action: format!("/instructions/{project}/{file}/agents"),
        file_name: file.to_owned(),
        switches,
        uninstalled,
        problem: placements_problem(snap),
        signin: crate::auth::signin_href(&back),
        back,
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum ReachMode {
    /// Global opt-out stops mxtp from linking the file, and agents without a home file are ignored.
    Global,
    /// Project `off` only silences unread warnings; it cannot stop native or shared-bridge reads.
    Project,
}

/// One file's row, respecting per-agent opt-outs (`global-off` / `project.off`) and
/// explicit bridges (`project.bridge`) so silenced or bridged agents clear `"Not read by …"`.
#[allow(clippy::too_many_arguments)]
fn reach_row(
    name: &str,
    href: String,
    editable: bool,
    reach: &[(HarnessKind, Access)],
    present: &[HarnessKind],
    size: SizeReadout,
    delivered: bool,
    place: InstructionPlace,
    is_silenced: impl Fn(HarnessKind) -> bool,
    is_bridged: impl Fn(HarnessKind) -> bool,
    mode: ReachMode,
) -> InstructionRow {
    let readers: Vec<HarnessKind> = reach
        .iter()
        .filter(|(k, a)| match mode {
            ReachMode::Global => !is_silenced(*k) && (a.reads() || is_bridged(*k)),
            ReachMode::Project => a.reads() || (!is_silenced(*k) && is_bridged(*k)),
        })
        .map(|(k, _)| *k)
        .collect();
    let skipped: Vec<HarnessKind> = reach
        .iter()
        .filter(|(k, a)| {
            !is_silenced(*k)
                && !is_bridged(*k)
                && !a.reads()
                && (mode == ReachMode::Project || readers_of(*k).and_then(|r| r.home).is_some())
        })
        .map(|(k, _)| *k)
        .collect();
    let (marks, _) = marks(&readers, present);
    let flag = if !delivered {
        String::new()
    } else if readers.is_empty() && !skipped.is_empty() {
        "No agent reads it".to_owned()
    } else if skipped.is_empty() {
        String::new()
    } else {
        format!("Not read by {}", join_names(&skipped))
    };
    InstructionRow {
        name: name.to_owned(),
        dom: place.dom.clone(),
        scope_label: String::new(),
        href,
        editable,
        marks,
        flag,
        lines: size.lines,
        bytes: size.bytes,
        size_label: size.label,
        size_title: size.title,
        size_warn: size.warn,
        risk: Risk::default(),
        place,
    }
}

/// What the scanner found in a project's instruction file (none for files not in git).
fn project_flags(snap: &Snapshot, project: &Slug, name: &str) -> Risk {
    snap.catalog
        .instructions
        .iter()
        .find(|f| f.scope == Scope::Project(project.clone()) && f.file_name == name)
        .map_or_else(Risk::default, |f| {
            Risk::for_item(
                &f.flags,
                crate::flag_acks::instruction_key(&f.scope, &f.file_name),
                format!("/instructions/{project}/{}", f.file_name),
                &snap.dismissed_flags,
            )
        })
}

fn project_text<'a>(
    snap: &'a Snapshot,
    project: &Slug,
    name: &str,
    facts: &'a ProjectFacts,
) -> Option<&'a str> {
    if name == "CLAUDE.local.md" {
        return facts.local_text.as_deref();
    }
    if let Some(extra) = facts.extra_text.get(name) {
        return Some(extra.as_str());
    }
    snap.catalog
        .instructions
        .iter()
        .find(|f| f.scope == Scope::Project(project.clone()) && f.file_name == name)
        .map(|f| f.body.raw().as_str())
}

fn scope_list_back(scope: &ViewScope) -> String {
    match scope {
        ViewScope::All => "/instructions?scope=all".to_owned(),
        ViewScope::Global => "/instructions".to_owned(),
        ViewScope::Project(p) => format!("/instructions?scope={p}"),
    }
}

#[allow(clippy::too_many_arguments)]
fn project_instructions(
    snap: &Snapshot,
    scope: &ViewScope,
    project: &Slug,
    present: &[HarnessKind],
    facts: &InstructionFacts,
    num: String,
    title: String,
    label_scope: bool,
) -> InstructionSection {
    let pf = facts.projects.get(project).cloned().unwrap_or_default();
    let setting = facts.claude.effective();
    let list_back = scope_list_back(scope);
    let rows = crate::instructions_manage::listed(&pf)
        .iter()
        .map(|name| {
            let reach = project_reach(present, &pf, name, setting);
            let text = project_text(snap, project, name, &pf).unwrap_or("");
            let size = size_readout(text);
            let href = format!("/instructions/{project}/{name}");
            let editable = snap
                .catalog
                .instructions
                .iter()
                .any(|f| f.scope == Scope::Project(project.clone()) && f.file_name == *name);
            let rule = snap
                .catalog
                .placements
                .project_instruction_rule(project.as_str(), name);
            let place =
                build_project_place(snap, project, present, &reach, &pf, name, list_back.clone());
            let mut row = reach_row(
                name,
                href,
                editable,
                &reach,
                present,
                size,
                true,
                place,
                |k| rule.is_some_and(|r| r.off.contains(&k)),
                |k| {
                    rule.is_some_and(|r| r.bridge.contains(&k))
                        && bridge_for_project_instruction(name, k)
                            .is_some_and(|b| !bridge_occupied(&pf, &b))
                },
                ReachMode::Project,
            );
            row.risk = project_flags(snap, project, name);
            if label_scope {
                row.scope_label = project.to_string();
            }
            row
        })
        .collect();
    let actions = if label_scope {
        Vec::new()
    } else {
        PROJECT_FILES
            .iter()
            .filter(|f| !pf.present.contains_key(**f))
            .map(|f| ActionLink {
                label: format!("New {f}"),
                href: format!("/instructions/{project}/{f}/create"),
            })
            .collect()
    };
    InstructionSection {
        num,
        title,
        rows,
        empty: "This repo has no AGENTS.md or CLAUDE.md.",
        actions,
    }
}

fn global_instructions(
    snap: &Snapshot,
    scope: &ViewScope,
    present: &[HarnessKind],
    facts: &InstructionFacts,
    num: String,
) -> InstructionSection {
    let reach = global_reach(present, facts);
    let label_scope = scope.is_all();
    let list_back = scope_list_back(scope);
    let rows: Vec<InstructionRow> = snap
        .catalog
        .instructions
        .iter()
        .filter(|f| f.scope == Scope::Global)
        .map(|f| {
            let href = format!("/instructions/global/{}", f.file_name);
            let size = size_readout(f.body.raw().as_str());
            let place = build_global_place(
                snap,
                present,
                &reach,
                facts,
                &f.file_name,
                list_back.clone(),
            );
            let mut row = reach_row(
                &f.file_name,
                href.clone(),
                true,
                &reach,
                present,
                size,
                snap.delivered,
                place,
                |k| snap.catalog.placements.instruction_global_off(k),
                |_| false,
                ReachMode::Global,
            );
            row.risk = Risk::for_item(
                &f.flags,
                crate::flag_acks::instruction_key(&f.scope, &f.file_name),
                href,
                &snap.dismissed_flags,
            );
            if label_scope {
                "Global".clone_into(&mut row.scope_label);
            }
            row
        })
        .collect();
    let actions = scope
        .project()
        .filter(|_| !rows.is_empty())
        .map(|p| ActionLink {
            label: "Copy to this project".to_owned(),
            href: format!("/instructions/{p}/AGENTS.md/from-global"),
        })
        .into_iter()
        .collect();
    InstructionSection {
        num,
        title: "Global".to_owned(),
        rows,
        empty: "Your knowledge repo has no AGENTS.md yet.",
        actions,
    }
}

/// Agents on this machine whose home file has text of its own (excluding hub-local kept items).
fn own_rows(
    present: &[HarnessKind],
    facts: &InstructionFacts,
    keep: &mixtape_core::catalog::Keep,
) -> (Vec<OwnRow>, usize) {
    let mut rows = Vec::new();
    let mut kept = 0usize;
    for &k in present {
        let Some(home) = facts.homes.get(&k) else {
            continue;
        };
        let Some(text) = home.own_text.as_deref() else {
            continue;
        };
        if keep.keeps(mixtape_core::catalog::KeepKind::Instruction, &home.shown) {
            kept += 1;
            continue;
        }
        let imports = home
            .files
            .values()
            .any(|f| matches!(f, HomeFile::ImportsGlobal { .. }));
        rows.push(OwnRow {
            key: mixtape_core::catalog::Keep::key(
                mixtape_core::catalog::KeepKind::Instruction,
                &home.shown,
            ),
            icon: crate::assets::agent_mark(k),
            agent: short(k),
            agent_id: k.id(),
            shown: home.shown.clone(),
            note: if imports {
                "Imports Global and has text of its own".to_owned()
            } else {
                "Its own text, not Global".to_owned()
            },
            lines: lines_of(text),
            href: format!("/instructions/global/{}/use-global", k.id()),
        });
    }
    (rows, kept)
}

/// Collects remote outside home instruction files reported by paired machines other than
/// the hub (`HarnessReport::instructions_outside`, plus a fallback for older clients with
/// `instructions == "separate"`), matched against waiting/approved `Kind::Instruction`
/// proposals and machine-qualified `[keep]` entries (`instruction:<machine_lower>:<shown>`).
/// Returns `(rows, kept_count)`.
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_own_rows(
    s: &crate::AppState,
    keep: &mixtape_core::catalog::Keep,
) -> (Vec<RemoteOwnRow>, usize) {
    use std::collections::BTreeSet;

    use mixtape_core::catalog::{Keep, KeepKind};
    use mixtape_core::distribution::OutsideInstructionSummary;
    use mixtape_core::proposal::{Kind as ProposalKind, State as ProposalStage};

    let Some(w) = &s.writer else {
        return (Vec::new(), 0);
    };
    let clients = w.clients.list();
    let waiting = crate::proposal_review::waiting_instructions(s);
    let global_path = s.sources.knowledge.join("AGENTS.md");
    let global_text = mixtape_fs::safe_path::read_bounded_regular(
        &global_path,
        mixtape_fs::outside_instructions::MAX_BYTES,
    )
    .ok()
    .and_then(|b| String::from_utf8(b).ok())
    .unwrap_or_default();

    let mut rows = Vec::new();
    let mut kept_count = 0usize;
    let mut seen: BTreeSet<(String, &'static str, String)> = BTreeSet::new();

    for client in &clients {
        if client.machine.eq_ignore_ascii_case(&s.hub) {
            continue;
        }
        let Some(report) = client.report.as_ref() else {
            continue;
        };
        let approved_names: BTreeSet<String> = w
            .proposals
            .of_client(&client.id)
            .into_iter()
            .filter(|st| {
                st.kind == ProposalKind::Instruction && st.state == ProposalStage::Approved
            })
            .map(|st| st.name)
            .collect();
        let machine_lower = client.machine.to_ascii_lowercase();
        for harness in &report.harnesses {
            let fallback: Vec<OutsideInstructionSummary> =
                if harness.instructions_outside.is_empty() && harness.instructions == "separate" {
                    readers_of(harness.kind)
                        .and_then(|r| r.home)
                        .map(|h| {
                            let shown = format!("~/{}", h.shared);
                            OutsideInstructionSummary {
                                key: Keep::key(KeepKind::Instruction, &shown),
                                shown,
                                imports_global: false,
                                lines: 0,
                                bytes: 0,
                                has_secret: false,
                                blocked: None,
                            }
                        })
                        .into_iter()
                        .collect()
                } else {
                    Vec::new()
                };
            for item in harness.instructions_outside.iter().chain(&fallback) {
                let keep_key =
                    Keep::remote_key(KeepKind::Instruction, &client.machine, &item.shown);
                if keep.items.contains(&keep_key) {
                    kept_count += 1;
                    continue;
                }
                if !seen.insert((machine_lower.clone(), harness.kind.id(), item.shown.clone())) {
                    continue;
                }
                let matched_proposal = waiting
                    .iter()
                    .find(|p| p.client_id == client.id && p.proposal.found == item.shown)
                    .or_else(|| {
                        waiting.iter().find(|p| {
                            p.client_id == client.id
                                && p.proposal.found.is_empty()
                                && p.proposal.name == harness.kind.id()
                        })
                    });
                if matched_proposal.is_none() && approved_names.contains(harness.kind.id()) {
                    continue;
                }
                let (state, note, proposal_id) = if item.has_secret || item.blocked.is_some() {
                    let msg = item.blocked.clone().unwrap_or_else(|| {
                        "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                            .to_owned()
                    });
                    (
                        "blocked",
                        format!("{msg}.").replace("..", "."),
                        String::new(),
                    )
                } else if let Some(prop) = matched_proposal {
                    let incoming = prop
                        .files()
                        .ok()
                        .and_then(|f| f.into_iter().next())
                        .and_then(|(_, b, _)| String::from_utf8(b).ok());
                    let already = incoming.as_deref().is_some_and(|own| {
                        !global_text.is_empty()
                            && mixtape_harness::instructions::contained(own, &global_text, |_| {
                                false
                            })
                    });
                    if already {
                        (
                            "same",
                            format!(
                                "Every line from {} is already in Global AGENTS.md.",
                                client.machine
                            ),
                            String::new(),
                        )
                    } else {
                        (
                            "new",
                            format!(
                                "Staged from {}. Merge adds its text to the end of Global AGENTS.md without overwriting existing lines.",
                                client.machine
                            ),
                            prop.id.clone(),
                        )
                    }
                } else {
                    (
                        "pending",
                        format!(
                            "Waiting for {} to stage this file on its next check-in.",
                            client.machine
                        ),
                        String::new(),
                    )
                };
                let size_label = if item.bytes > 0 {
                    format!(
                        "{} · {} {}",
                        format_bytes(item.bytes as usize),
                        item.lines,
                        if item.lines == 1 { "line" } else { "lines" }
                    )
                } else {
                    String::new()
                };
                rows.push(RemoteOwnRow {
                    machine: client.machine.clone(),
                    key: item.key.clone(),
                    keep_key,
                    icon: crate::assets::agent_mark(harness.kind),
                    agent: short(harness.kind),
                    agent_id: harness.kind.id(),
                    shown: item.shown.clone(),
                    size_label,
                    imports_global: item.imports_global,
                    state,
                    note,
                    has_secret: item.has_secret,
                    proposal_id,
                });
            }
        }
    }
    rows.sort_by(|a, b| {
        (a.machine.to_ascii_lowercase(), a.agent_id, a.shown.as_str()).cmp(&(
            b.machine.to_ascii_lowercase(),
            b.agent_id,
            b.shown.as_str(),
        ))
    });
    (rows, kept_count)
}

fn claude_option(facts: &InstructionFacts, num: String, back: String) -> ClaudeOption {
    let words = [
        (
            ClaudeAgentsMd::WhenNoClaudeMd,
            "Only when there's no CLAUDE.md (Claude Code's default)",
        ),
        (ClaudeAgentsMd::Alongside, "Always, as well as CLAUDE.md"),
        (ClaudeAgentsMd::Never, "Never"),
    ];
    let setting = facts.claude.effective();
    let note = match (facts.claude.placed, facts.claude.machine.as_deref()) {
        (Some(placed), Some(m)) if claude_choice(m) != Some(placed) => {
            "This machine still has another setting; it changes with the next update.".to_owned()
        }
        (None, Some(m)) if claude_choice(m).is_none() => {
            format!("This machine's Claude Code says {m}.")
        }
        _ => String::new(),
    };
    ClaudeOption {
        num,
        choices: words
            .iter()
            .map(|(c, label)| Choice {
                value: c.id().to_owned(),
                label: (*label).to_owned(),
                checked: setting == *c,
                disabled: false,
            })
            .collect(),
        note,
        effective_alongside: setting == ClaudeAgentsMd::Alongside,
        back,
    }
}

#[must_use]
pub fn instructions(
    snap: &Snapshot,
    scope: &ViewScope,
    facts: &InstructionFacts,
) -> InstructionsList {
    let present = present_agents(snap);
    let mut sections = Vec::new();
    match scope {
        ViewScope::All => {
            sections.push(global_instructions(
                snap,
                scope,
                &present,
                facts,
                roman(sections.len()),
            ));
            for p in &snap.projects {
                let sec = project_instructions(
                    snap,
                    scope,
                    &p.project,
                    &present,
                    facts,
                    roman(sections.len()),
                    p.project.to_string(),
                    true,
                );
                if !sec.rows.is_empty() {
                    sections.push(sec);
                }
            }
        }
        ViewScope::Global => {
            sections.push(global_instructions(
                snap,
                scope,
                &present,
                facts,
                roman(sections.len()),
            ));
        }
        ViewScope::Project(project) => {
            sections.push(project_instructions(
                snap,
                scope,
                project,
                &present,
                facts,
                "I".to_owned(),
                "This project".to_owned(),
                false,
            ));
            sections.push(global_instructions(
                snap,
                scope,
                &present,
                facts,
                roman(sections.len()),
            ));
        }
    }
    let files = sections.iter().map(|s| s.rows.len()).sum();
    let show_global_extras = !matches!(scope, ViewScope::Project(_));
    let (own, kept) = if show_global_extras {
        own_rows(&present, facts, &snap.catalog.placements.keep)
    } else {
        (Vec::new(), 0)
    };
    let own_num = roman(sections.len());
    let importable = own.len();
    // Surface Claude's AGENTS.md rule on Global, All, AND Project views whenever Claude Code is present.
    let claude = present.contains(&HarnessKind::ClaudeCode).then(|| {
        claude_option(
            facts,
            roman(sections.len() + usize::from(!own.is_empty())),
            scope_list_back(scope),
        )
    });
    InstructionsList {
        sections,
        own_num,
        own,
        remote_own: Vec::new(),
        proposals: crate::proposal_review::FromMachines::default(),
        kept,
        importable,
        claude,
        files,
    }
}

/// Full Instructions page view, attaching remote paired machines' separate home instruction
/// files and waiting `Kind::Instruction` proposals on Global / All scopes.
#[must_use]
pub(crate) fn instructions_page(
    s: &crate::AppState,
    snap: &Snapshot,
    scope: &ViewScope,
    facts: &InstructionFacts,
) -> InstructionsList {
    let mut v = instructions(snap, scope, facts);
    if !matches!(scope, ViewScope::Project(_)) {
        let (remote_own, kept_remote) = remote_own_rows(s, &snap.catalog.placements.keep);
        let remote_importable = remote_own
            .iter()
            .filter(|r| r.state == "new" && !r.proposal_id.is_empty())
            .count();
        v.proposals = crate::proposal_review::for_instructions(s);
        v.kept += kept_remote;
        v.importable += remote_importable;
        v.remote_own = remote_own;
        let has_own_section = !v.own.is_empty() || !v.remote_own.is_empty() || v.kept > 0;
        if let Some(c) = v.claude.as_mut() {
            c.num = roman(v.sections.len() + usize::from(has_own_section));
        }
    }
    v
}

#[derive(Debug)]
pub struct InstructionDetail {
    pub title: String,
    pub path: String,
    pub dom: String,
    pub bytes: usize,
    pub lines: usize,
    pub size_summary: String,
    pub size_warn: bool,
    pub size_hint: String,
    /// Interactive per-agent switches and collapsed uninstalled list.
    pub place: InstructionPlace,
    /// Global `Claude reads AGENTS.md` rule surfaced directly on project `AGENTS.md` / `CLAUDE.md`.
    pub claude: Option<ClaudeOption>,
    pub body_html: String,
    pub raw_markdown: String,
    pub actions: Vec<ActionLink>,
    /// The hub's editor can open it (it is in git).
    pub editable: bool,
    pub risk: Risk,
}

fn global_instruction_detail(
    snap: &Snapshot,
    file: &str,
    facts: &InstructionFacts,
    present: &[HarnessKind],
    memory: &std::collections::HashSet<&str>,
) -> Option<InstructionDetail> {
    let f = snap
        .catalog
        .instructions
        .iter()
        .find(|f| f.scope == Scope::Global && f.file_name == file)?;
    let reach = global_reach(present, facts);
    let back = format!("/instructions/global/{}", f.file_name);
    let place = build_global_place(snap, present, &reach, facts, &f.file_name, back.clone());
    let size = size_readout(f.body.raw().as_str());
    let actions = snap
        .projects
        .iter()
        .map(|p| ActionLink {
            label: format!("Copy to {}", p.project),
            href: format!("/instructions/{}/AGENTS.md/from-global", p.project),
        })
        .collect();
    Some(InstructionDetail {
        title: format!("Global {}", f.file_name),
        path: f.path.clone(),
        dom: place.dom.clone(),
        bytes: size.bytes,
        lines: size.lines,
        size_summary: size.summary,
        size_warn: size.warn,
        size_hint: size.hint,
        place,
        claude: None,
        body_html: markdown::render(&f.body, memory),
        raw_markdown: f.body.raw().as_str().to_owned(),
        actions,
        editable: true,
        risk: Risk::for_item(
            &f.flags,
            crate::flag_acks::instruction_key(&f.scope, &f.file_name),
            back,
            &snap.dismissed_flags,
        ),
    })
}

#[must_use]
pub fn instruction_detail(
    snap: &Snapshot,
    scope: &str,
    file: &str,
    facts: &InstructionFacts,
) -> Option<InstructionDetail> {
    let present = present_agents(snap);
    let memory = memory_names(&snap.catalog);
    if scope == "global" {
        return global_instruction_detail(snap, file, facts, &present, &memory);
    }
    let project = snap
        .projects
        .iter()
        .find(|p| p.project.as_str() == scope)?
        .project
        .clone();
    let pf = facts.projects.get(&project).cloned().unwrap_or_default();
    let name = crate::instructions_manage::listed(&pf)
        .into_iter()
        .find(|n| *n == file)?;
    let text = project_text(snap, &project, name, &pf)?;
    let reach = project_reach(&present, &pf, name, facts.claude.effective());
    let back = format!("/instructions/{project}/{name}");
    let place = build_project_place(snap, &project, &present, &reach, &pf, name, back.clone());
    let size = size_readout(text);
    let mut actions = Vec::new();
    if name == "CLAUDE.md" {
        let has_real_agents =
            pf.present.contains_key("AGENTS.md") && !pf.mixtape_bridges.contains("AGENTS.md");
        actions.push(ActionLink {
            label: if has_real_agents {
                "Merge into AGENTS.md".to_owned()
            } else {
                "Make it AGENTS.md".to_owned()
            },
            href: format!("/instructions/{project}/CLAUDE.md/to-agents"),
        });
    }
    if crate::instructions_manage::PROJECT_FILES.contains(&name) {
        actions.push(ActionLink {
            label: "Move to Global".to_owned(),
            href: format!("/instructions/{project}/{name}/to-global"),
        });
    }
    let claude = (matches!(name, "AGENTS.md" | "CLAUDE.md")
        && present.contains(&HarnessKind::ClaudeCode))
    .then(|| claude_option(facts, String::new(), back));
    let shown = snap
        .catalog
        .instructions
        .iter()
        .find(|f| f.scope == Scope::Project(project.clone()) && f.file_name == name)
        .map(|f| f.path.clone());
    let editable = shown.is_some();
    Some(InstructionDetail {
        title: format!("{project} · {name}"),
        path: shown.unwrap_or_else(|| format!("{project}/{name}")),
        dom: place.dom.clone(),
        bytes: size.bytes,
        lines: size.lines,
        size_summary: size.summary,
        size_warn: size.warn,
        size_hint: size.hint,
        place,
        claude,
        body_html: markdown::render(&Untrusted::new(Markdown(text.to_owned())), &memory),
        raw_markdown: text.to_owned(),
        actions,
        editable,
        risk: project_flags(snap, &project, name),
    })
}
