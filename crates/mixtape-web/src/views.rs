//! View models: what each page shows, built from one snapshot of the store.

mod hooks;
mod instructions;
mod machines;
mod memory;
mod overview;
mod page;
mod risk;
mod skills;

#[cfg(test)]
mod tests;

use std::collections::{BTreeSet, HashSet};

use mixtape_core::catalog::Catalog;
use mixtape_core::distribution::{HarnessView, ProjectView};
use mixtape_core::kernel::HarnessKind;

use crate::icons;

/// Hides values that look like credentials in a hook's command (in `mixtape-core`, so the
/// scripts Bring in carries are held to the same check).
pub use mixtape_core::catalog::secret::mask_secrets;

pub use hooks::{
    FoundHookRow, Hooks, MixtapeHookRow, RemoteOutsideHookRow, hooks, remote_outside_hooks,
};
pub use instructions::{
    ActionLink, ClaudeOption, InstructionDetail, InstructionRow, InstructionSection,
    InstructionsList, OwnRow, RemoteOwnRow, instruction_detail, instructions,
};
pub(crate) use instructions::{instructions_page, remote_own_rows};
pub(crate) use machines::ago;
pub use machines::{
    ClientMessage, ClientNote, HarnessLine, Machine, PairedClient, ReportedLine, T3OverlayTip,
    classify_client_message, machines, reported_lines, t3_overlay_tip,
};
pub use memory::{
    DreamAgentChoice, DreamMachineChoice, DreamRunView, DreamScopeRow, DreamView, LinkRow,
    MemoryDetail, MemoryImport, MemoryList, MemoryRow, dream, memory, memory_detail,
};
pub use overview::{FlaggedItem, Notice, NoticeCategory, Overview, ProblemRow, Tile, overview};
pub use page::{
    Choice, NavItem, OthersView, Page, ViewScope, resolve_scope, resolve_view_scope, stripe,
};
pub use risk::{Risk, RiskLine};
pub(crate) use skills::rewrite_frontmatter_name;
pub use skills::{
    SkillDetail, SkillDrawerMachines, SkillGroup, SkillMachineMeta, SkillMachineRow, SkillMachines,
    SkillRow, SkillSection, SkillsList, annotate_skill_machines, default_copy_slug,
    hub_receives_skill, skill_detail, skill_machines, skills, skills_library,
};

/// Everything read for one request.
#[derive(Debug)]
pub struct Snapshot {
    pub catalog: std::sync::Arc<Catalog>,
    pub harnesses: Vec<HarnessView>,
    pub projects: Vec<ProjectView>,
    /// Sources, copies and conflicts of skills, worked out once per read.
    pub library: crate::library::Index,
    /// What sits outside Mixtape on this machine (`mixtape_fs::outside`).
    pub outside: mixtape_fs::outside::Outside,
    /// This machine has applied everything the owner saved (`distribute::delivered`).
    /// Until it has, an agent lacking a skill or file is "not sent yet", not a problem,
    /// so rows carry no such flags.
    pub delivered: bool,
    /// Canonical keys of currently flagged items whose owner dismissal matches the current
    /// content SHA-256 on disk (`crate::flag_acks`).
    pub dismissed_flags: BTreeSet<String>,
}

/// A path as HTML that wraps only after a `/` (a `<wbr>` there), so a long path never breaks
/// inside a file name on a phone. Escaped here; templates mark the result `|safe`.
#[must_use]
pub fn breakable(path: &str) -> String {
    let mut out = String::with_capacity(path.len() + 16);
    for c in path.chars() {
        match c {
            '&' => out.push_str("&amp;"),
            '<' => out.push_str("&lt;"),
            '>' => out.push_str("&gt;"),
            '"' => out.push_str("&quot;"),
            '\'' => out.push_str("&#39;"),
            '/' => out.push_str("/<wbr>"),
            c => out.push(c),
        }
    }
    out
}

/// Short names, as people say them.
pub(crate) const fn short(kind: HarnessKind) -> &'static str {
    match kind {
        HarnessKind::ClaudeCode => "Claude",
        HarnessKind::ClaudeDesktop => "Claude Desktop",
        HarnessKind::Codex => "Codex",
        HarnessKind::OpenCode => "OpenCode",
        HarnessKind::Pi => "Pi",
        HarnessKind::Antigravity => "Antigravity",
        HarnessKind::Amp => "Amp",
        HarnessKind::Muse => "Muse",
        HarnessKind::Grok => "Grok",
        HarnessKind::Cursor => "Cursor",
        HarnessKind::Gemini => "Gemini",
        HarnessKind::Copilot => "Copilot",
        HarnessKind::Kiro => "Kiro",
        HarnessKind::T3 => "T3 Code",
        HarnessKind::Herdr => "Herdr",
    }
}

/// The marks for agents that have something: one sparkles mark when every agent set up
/// here has it.
#[must_use]
pub(crate) fn agent_marks(snap: &Snapshot, have: &[HarnessKind]) -> (Vec<AgentMark>, bool) {
    marks(have, &present_agents(snap))
}

/// Live agent visibility marks for a skill name across every agent set up on this machine.
#[must_use]
pub(crate) fn skill_agent_marks(snap: &Snapshot, name: &str) -> (Vec<AgentMark>, bool) {
    let present = present_agents(snap);
    let have: Vec<HarnessKind> = present
        .iter()
        .copied()
        .filter(|&k| harness(snap, k).is_some_and(|h| h.sees(name)))
        .collect();
    marks(&have, &present)
}

pub(crate) fn join_names(kinds: &[HarnessKind]) -> String {
    let names: Vec<&str> = kinds.iter().map(|&k| short(k)).collect();
    match names.as_slice() {
        [] => String::new(),
        [one] => (*one).to_owned(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

pub(crate) fn plural(n: usize, one: &str, many: &str) -> String {
    if n == 1 {
        format!("1 {one}")
    } else {
        format!("{n} {many}")
    }
}

/// Roman numeral for a 1-based section index, falling back to decimal past 20.
fn roman(index_zero_based: usize) -> String {
    const TABLE: [&str; 20] = [
        "I", "II", "III", "IV", "V", "VI", "VII", "VIII", "IX", "X", "XI", "XII", "XIII", "XIV",
        "XV", "XVI", "XVII", "XVIII", "XIX", "XX",
    ];
    TABLE
        .get(index_zero_based)
        .map_or_else(|| (index_zero_based + 1).to_string(), |s| (*s).to_owned())
}

fn matches(q: &str, fields: &[&str]) -> bool {
    let q = q.trim().to_lowercase();
    q.is_empty() || fields.iter().any(|f| f.to_lowercase().contains(&q))
}

fn memory_names(catalog: &Catalog) -> HashSet<&str> {
    catalog.memory.iter().map(|m| m.name.as_str()).collect()
}

fn harness(snap: &Snapshot, kind: HarnessKind) -> Option<&HarnessView> {
    snap.harnesses.iter().find(|h| h.kind == kind)
}

/// Agents set up for this login on the hub.
fn present_agents(snap: &Snapshot) -> Vec<HarnessKind> {
    HarnessKind::agents()
        .filter(|&k| harness(snap, k).is_some_and(|h| h.present))
        .collect()
}

// ---------------------------------------------------------------- agent marks

#[derive(Debug, Clone)]
pub struct AgentMark {
    pub icon: &'static str,
    pub label: String,
}

/// The marks for a set of agents: one sparkles mark when every agent present has it.
fn marks(have: &[HarnessKind], present: &[HarnessKind]) -> (Vec<AgentMark>, bool) {
    let all = !present.is_empty() && present.iter().all(|k| have.contains(k));
    if all {
        return (
            vec![AgentMark {
                icon: crate::assets::all_agents_mark(),
                label: "Every agent has it".to_owned(),
            }],
            true,
        );
    }
    let marks = have
        .iter()
        .map(|&k| AgentMark {
            icon: crate::assets::agent_mark(k),
            label: format!("{} has it", short(k)),
        })
        .collect();
    (marks, false)
}

#[derive(Debug, Clone)]
pub struct AgentState {
    pub icon: &'static str,
    pub name: &'static str,
    pub state: String,
    /// `ok`, `warn` or `muted`.
    pub class: &'static str,
}

impl AgentState {
    /// The status badge drawn on the agent's mark.
    #[must_use]
    pub fn badge(&self) -> &'static str {
        match self.class {
            "ok" => icons::BADGE_OK,
            "warn" => icons::BADGE_MISSING,
            _ => icons::BADGE_ABSENT,
        }
    }
}
