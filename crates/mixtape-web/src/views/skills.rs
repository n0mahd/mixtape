//! Skills list, library decoration, skill detail, and frontmatter/slug helpers.

use mixtape_core::catalog::{MachineMode, Placement, Placements, Skill, SkillHome};
use mixtape_core::distribution::ProjectView;
use mixtape_core::kernel::{HarnessKind, Scope, Slug};

use super::page::{Choice, ViewScope};
use super::risk::Risk;
use super::{
    AgentMark, AgentState, Snapshot, harness, join_names, marks, matches, memory_names,
    present_agents, roman, short,
};
use crate::markdown;

/// Compact per-machine summary shown in `.row-meta` on `/skills` (omitted when all paired
/// machines receive the skill).
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SkillMachineMeta {
    pub text: String,
    pub title: String,
}

/// Calm per-machine / requirement summary shown inside a skill row's drawer on `/skills`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SkillDrawerMachines {
    pub headline: String,
    pub detail: Option<String>,
    pub manage_href: Option<String>,
}

/// One paired machine's row in the skill detail sidebar's `Machines` disclosure.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SkillMachineRow {
    pub name: String,
    pub hub: bool,
    pub active: bool,
    /// Configured placement mode (`"auto"`, `"off"`, or `"on"`).
    pub mode: &'static str,
    /// Mode submitted by clicking the switch once (reversible 1-click state machine).
    pub next_mode: &'static str,
    /// Value `optimistic.js` writes to `input[name=mode]` after flipping to ON.
    pub flip_on_value: &'static str,
    /// Value `optimistic.js` writes to `input[name=mode]` after flipping to OFF.
    pub flip_off_value: &'static str,
    /// Muted plain-English subtitle; `None` when active normally (omitted from DOM).
    pub subtitle: Option<String>,
}

/// The `Machines` sidebar disclosure on a skill detail page (Option C — Smart Hybrid).
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SkillMachines {
    pub show: bool,
    pub open: bool,
    pub summary: String,
    pub rows: Vec<SkillMachineRow>,
    pub helper: String,
    pub reset_label: Option<&'static str>,
    pub has_overrides: bool,
}

#[derive(Debug, Clone)]
pub struct SkillRow {
    pub name: String,
    pub description: String,
    pub href: Option<String>,
    pub marks: Vec<AgentMark>,
    pub all: bool,
    /// A short warning shown on the row, such as "Not in Pi".
    pub flag: String,
    /// Agents that should have it and don't (see `lacking`).
    pub missing: Vec<HarnessKind>,
    pub agents: Vec<AgentState>,
    pub path: String,
    pub files: usize,
    /// A project skill with the same name as a global one.
    pub also_global: bool,
    /// The skill's home key (`private`, `public` or a project); empty outside Mixtape.
    pub home: String,
    /// Shown on the row when viewing `All` scope (`"Global"` or the project name); empty otherwise.
    pub scope_label: String,
    /// Where the `skills` CLI installed it from, as `owner/repo`.
    pub source: Option<String>,
    /// Validated `https://github.com/...` URL when installed from GitHub.
    pub github_url: Option<String>,
    /// Compact deterministic tool/source tag shown beside the skill name.
    pub tool_tag: Option<String>,
    /// Full attribution source shown in the drawer (`owner/repo`, lock source, or frontmatter `source`).
    pub display_source: Option<String>,
    /// Optional author from `SKILL.md` frontmatter.
    pub author: Option<String>,
    /// Optional validated `https://` homepage URL from `SKILL.md` frontmatter.
    pub homepage: Option<String>,
    /// A same-named copy elsewhere has different text.
    pub conflict: bool,
    /// Why it needs attention, in plain words; empty when it doesn't.
    pub reasons: Vec<String>,
    /// Commands or paths required on a machine (`requires` in frontmatter).
    pub requires: Vec<String>,
    /// Compact per-machine status in `.row-meta` (omitted when all paired machines are active).
    pub machine_meta: Option<SkillMachineMeta>,
    /// Per-machine or requirement note shown in the drawer above `.drawer-foot`.
    pub drawer_machines: Option<SkillDrawerMachines>,
    /// What the content scanner found; empty when nothing.
    pub risk: Risk,
}

impl SkillRow {
    /// The reasons other than the scanner's flags, which come first and show on their own.
    #[must_use]
    pub fn other_reasons(&self) -> &[String] {
        &self.reasons[self.risk.items.len().min(self.reasons.len())..]
    }

    /// The value a checkbox or hidden field carries: `home/name`.
    #[must_use]
    pub fn key(&self) -> String {
        format!("{}/{}", self.home, self.name)
    }

    /// Whether the drawer has deterministic provenance metadata to display.
    #[must_use]
    pub const fn has_provenance(&self) -> bool {
        self.tool_tag.is_some()
            || self.display_source.is_some()
            || self.author.is_some()
            || self.homepage.is_some()
    }
}

/// Skills in one section installed from the same source.
#[derive(Debug)]
pub struct SkillGroup {
    pub id: String,
    /// `owner/repo`.
    pub source: String,
    pub rows: Vec<SkillRow>,
}

#[derive(Debug)]
pub struct SkillSection {
    pub id: String,
    pub num: String,
    pub title: String,
    pub rows: Vec<SkillRow>,
    pub notice: Option<String>,
    /// Rows installed from one source, after `rows`.
    pub groups: Vec<SkillGroup>,
}

impl SkillSection {
    /// Every row, grouped or not.
    pub fn all_rows(&self) -> impl Iterator<Item = &SkillRow> {
        self.rows
            .iter()
            .chain(self.groups.iter().flat_map(|g| &g.rows))
    }

    /// How many rows it shows.
    #[must_use]
    pub fn shown(&self) -> usize {
        self.all_rows().count()
    }

    /// Whether its skills are Mixtape's own, so they can be selected and switched.
    #[must_use]
    pub fn in_mixtape(&self) -> bool {
        self.id != "outside"
    }

    /// Whether this section lists a project's own skills (not Global or Outside Mixtape).
    #[must_use]
    pub fn is_project(&self) -> bool {
        self.in_mixtape() && self.id != "global"
    }
}

#[derive(Debug)]
pub struct SkillsList {
    pub sections: Vec<SkillSection>,
    pub total: usize,
    pub q: String,
    /// Only rows that need attention are shown.
    pub attention: bool,
    /// How many rows need attention (after the search).
    pub attention_count: usize,
    /// Checkboxes and the bulk bar are shown.
    pub select: bool,
    /// Agents a bulk switch can name.
    pub agents: Vec<Choice>,
    /// Homes a bulk move can go to.
    pub destinations: Vec<Choice>,
    /// This list's own address, to come back to after a change, and the same encoded
    /// for a query string.
    pub back: String,
    pub back_enc: String,
    /// The Needs attention and Select switches, and New skill.
    pub attention_href: String,
    pub select_href: String,
    pub new_href: String,
    /// The query a closed row's drawer is fetched with when opened (scope, attention).
    pub drawer_query: String,
}

impl SkillsList {
    /// Returns this list's URL with `open=<key>` appended so a form redirect re-opens the row.
    #[must_use]
    pub fn open_href(&self, key: &str) -> String {
        let sep = if self.back.contains('?') { '&' } else { '?' };
        format!("{}{sep}open={key}", self.back)
    }
}

fn agent_states(have: &[HarnessKind], present: &[HarnessKind]) -> Vec<AgentState> {
    HarnessKind::agents()
        .map(|k| {
            let (state, class) = if !present.contains(&k) {
                ("not set up here".to_owned(), "muted")
            } else if have.contains(&k) {
                ("has it".to_owned(), "ok")
            } else {
                ("doesn't have it".to_owned(), "warn")
            };
            AgentState {
                icon: crate::assets::agent_mark(k),
                name: short(k),
                state,
                class,
            }
        })
        .collect()
}

/// The agents set up here that the owner wants to have `skill` and that don't. Empty until
/// this machine has applied everything the owner saved ([`Snapshot::delivered`]): before
/// that a missing link is "not sent yet", which Home's Send line already says. `home` is
/// for the home folders, where a skill used only in some projects is meant to be absent.
fn lacking(
    snap: &Snapshot,
    skill: &Skill,
    have: &[HarnessKind],
    present: &[HarnessKind],
    home: bool,
) -> Vec<HarnessKind> {
    let placement = snap.catalog.placements.of(&skill.home, &skill.name);
    if !snap.delivered || (home && !placement.global()) {
        return Vec::new();
    }
    present
        .iter()
        .copied()
        .filter(|&k| placement.wants(k) && !have.contains(&k))
        .collect()
}

/// The row's flag for agents that lack a skill they should have.
/// The row's flag for a skill no machine will install (its reason is in the drawer).
fn skipped_flag(skill: &Skill) -> Option<String> {
    skill.skipped.as_ref().map(|_| match skill.home {
        SkillHome::Project(_) => "Not linked for every agent".to_owned(),
        SkillHome::Private | SkillHome::Public => "Machines skip it".to_owned(),
    })
}

fn lack_flag(have: &[HarnessKind], missing: &[HarnessKind]) -> String {
    if missing.is_empty() {
        String::new()
    } else if have.is_empty() {
        "No agent has it".to_owned()
    } else {
        format!("Not in {}", join_names(missing))
    }
}

/// Generic POSIX shells, coreutils, and scripting runtimes omitted from row tool tags so
/// only actual domain tools appear as badges.
const GENERIC_BINS: [&str; 42] = [
    "sh", "bash", "zsh", "fish", "dash", "ash", "env", "git", "curl", "wget", "python", "python3",
    "pip", "pip3", "node", "npm", "npx", "jq", "awk", "sed", "grep", "find", "xargs", "tar",
    "gzip", "unzip", "zip", "ssh", "make", "cat", "ls", "rm", "cp", "mv", "mkdir", "chmod", "date",
    "mktemp", "diff", "patch", "base64", "tr",
];

fn domain_binary(req: &str) -> Option<&str> {
    let trimmed = req.trim().trim_end_matches('/');
    let base = trimmed.rsplit('/').next().unwrap_or(trimmed).trim();
    if base.is_empty()
        || base == "."
        || base == ".."
        || GENERIC_BINS.iter().any(|g| g.eq_ignore_ascii_case(base))
    {
        return None;
    }
    Some(base)
}

fn has_mcp_server(snap: &Snapshot, name: &str) -> bool {
    snap.catalog
        .mcp_servers
        .iter()
        .any(|s| s.name.as_str() == name)
        || snap
            .catalog
            .mcp_gateway
            .iter()
            .any(|s| s.name.as_str() == name)
}

/// Deterministic tool/source tag for a catalog skill row (zero fuzzy prose matching):
/// 1. Exact configured MCP server match (by skill slug or required binary).
/// 2. First non-generic frontmatter `requires` / `metadata.openclaw.requires.bins` binary.
/// 3. Display-only lock attribution (fallback GitHub or non-GitHub `.skill-lock.json`
///    source) or frontmatter `source` (when not already grouped under `"From <owner/repo>"`).
fn derive_tool_tag(
    snap: &Snapshot,
    skill: &Skill,
    grouped_source: Option<&str>,
    attribution_source: Option<&str>,
) -> Option<String> {
    if has_mcp_server(snap, skill.name.as_str()) {
        return Some(format!("MCP · {}", skill.name));
    }
    for bin in skill.requires.iter().filter_map(|r| domain_binary(r)) {
        if has_mcp_server(snap, bin) {
            return Some(format!("MCP · {bin}"));
        }
    }
    if let Some(bin) = skill.requires.iter().find_map(|r| domain_binary(r)) {
        return Some(bin.to_owned());
    }
    if grouped_source.is_none() {
        return attribution_source
            .or(skill.source.as_deref())
            .map(str::to_owned);
    }
    None
}

fn provenance_for(
    snap: &Snapshot,
    skill: &Skill,
) -> (
    Option<String>,
    Option<String>,
    Option<String>,
    Option<String>,
) {
    let grouped_source = snap.library.source(&skill.home, skill.name.as_str());
    let attribution_source = snap
        .library
        .display_source(&skill.home, skill.name.as_str());
    let tool_tag = derive_tool_tag(snap, skill, grouped_source, attribution_source);
    let display_source = attribution_source
        .or(skill.source.as_deref())
        .map(str::to_owned);
    (
        tool_tag,
        display_source,
        skill.author.clone(),
        skill.homepage.clone(),
    )
}

fn global_row(snap: &Snapshot, skill: &Skill, present: &[HarnessKind]) -> SkillRow {
    let have: Vec<HarnessKind> = present
        .iter()
        .copied()
        .filter(|&k| harness(snap, k).is_some_and(|h| h.sees(skill.name.as_str())))
        .collect();
    let missing = lacking(snap, skill, &have, present, true);
    let (marks, all) = marks(&have, present);
    let href = format!("/skills/{}/{}", skill.home.key(), skill.name);
    let risk = Risk::for_item(
        &skill.flags,
        crate::flag_acks::skill_key(&skill.home, &skill.name),
        href.clone(),
        &snap.dismissed_flags,
    );
    let (tool_tag, display_source, author, homepage) = provenance_for(snap, skill);
    SkillRow {
        home: skill.home.key().to_owned(),
        scope_label: String::new(),
        source: None,
        github_url: None,
        tool_tag,
        display_source,
        author,
        homepage,
        conflict: false,
        reasons: risk.lines(),
        risk,
        name: skill.name.to_string(),
        description: skill.description.clone(),
        href: Some(href),
        marks,
        all,
        flag: skipped_flag(skill).unwrap_or_else(|| lack_flag(&have, &missing)),
        missing,
        agents: agent_states(&have, present),
        path: skill.path.clone(),
        files: skill.files.len(),
        also_global: false,
        requires: skill.requires.clone(),
        machine_meta: None,
        drawer_machines: None,
    }
}

fn project_view<'a>(snap: &'a Snapshot, scope: &Scope) -> Option<&'a ProjectView> {
    let p = scope.project()?;
    snap.projects.iter().find(|v| &v.project == p)
}

fn project_have(view: &ProjectView, name: &str, present: &[HarnessKind]) -> Vec<HarnessKind> {
    view.harnesses
        .iter()
        .filter(|h| present.contains(&h.kind) && h.skills.iter().any(|s| s == name))
        .map(|h| h.kind)
        .collect()
}

/// How many of a project's skills Claude Code can't load (they sit only in `.agents/skills`).
pub(super) fn claude_missing(snap: &Snapshot, view: &ProjectView) -> usize {
    let present = present_agents(snap);
    if !present.contains(&HarnessKind::ClaudeCode) {
        return 0;
    }
    snap.catalog
        .skills
        .iter()
        .filter(|s| s.home == SkillHome::Project(view.project.clone()))
        .filter(|s| {
            let have = project_have(view, s.name.as_str(), &present);
            lacking(snap, s, &have, &present, false).contains(&HarnessKind::ClaudeCode)
        })
        .count()
}

/// The project section: the repo's skills and which agents load them.
fn project_section(
    snap: &Snapshot,
    view: &ProjectView,
    present: &[HarnessKind],
    id: String,
    num: String,
    title: String,
    label_scope: bool,
) -> SkillSection {
    let present = present.to_vec();
    let home = SkillHome::Project(view.project.clone());
    let rows: Vec<SkillRow> = snap
        .catalog
        .skills
        .iter()
        .filter(|s| s.home == home)
        .map(|s| {
            let have = project_have(view, s.name.as_str(), &present);
            let missing = lacking(snap, s, &have, &present, false);
            let (marks, all) = marks(&have, &present);
            let href = format!("/skills/{}/{}", s.home.key(), s.name);
            let risk = Risk::for_item(
                &s.flags,
                crate::flag_acks::skill_key(&s.home, &s.name),
                href.clone(),
                &snap.dismissed_flags,
            );
            let (tool_tag, display_source, author, homepage) = provenance_for(snap, s);
            SkillRow {
                home: s.home.key().to_owned(),
                scope_label: if label_scope {
                    view.project.to_string()
                } else {
                    String::new()
                },
                source: None,
                github_url: None,
                tool_tag,
                display_source,
                author,
                homepage,
                conflict: false,
                reasons: risk.lines(),
                risk,
                name: s.name.to_string(),
                description: s.description.clone(),
                href: Some(href),
                marks,
                all,
                flag: skipped_flag(s).unwrap_or_else(|| lack_flag(&have, &missing)),
                missing,
                agents: agent_states(&have, &present),
                path: s.path.clone(),
                files: s.files.len(),
                also_global: snap
                    .catalog
                    .skills
                    .iter()
                    .any(|g| g.home.scope() == Scope::Global && g.name == s.name),
                requires: s.requires.clone(),
                machine_meta: None,
                drawer_machines: None,
            }
        })
        .collect();
    let n = claude_missing(snap, view);
    SkillSection {
        id,
        num,
        title,
        rows,
        groups: Vec::new(),
        notice: (n > 0).then(|| {
            if n == 1 {
                "1 of this project's skills isn't linked for Claude yet — open it and turn Claude on to link it in .claude/skills."
                    .to_owned()
            } else {
                format!("{n} of this project's skills aren't linked for Claude yet — open each and turn Claude on to link it in .claude/skills.")
            }
        }),
    }
}

fn row_matches_query(r: &SkillRow, q: &str) -> bool {
    matches(
        q,
        &[
            &r.name,
            &r.description,
            r.tool_tag.as_deref().unwrap_or(""),
            r.display_source.as_deref().unwrap_or(""),
            r.author.as_deref().unwrap_or(""),
        ],
    )
}

#[must_use]
pub fn skills(snap: &Snapshot, scope: &ViewScope, q: &str) -> SkillsList {
    let present = present_agents(snap);
    let mut sections = Vec::new();
    let mut total = 0;

    match scope {
        ViewScope::All => {
            let global: Vec<SkillRow> = snap
                .catalog
                .skills
                .iter()
                .filter(|s| s.home.scope() == Scope::Global)
                .map(|s| {
                    let mut row = global_row(snap, s, &present);
                    "Global".clone_into(&mut row.scope_label);
                    row
                })
                .collect();
            total += global.len();
            sections.push(SkillSection {
                id: "global".to_owned(),
                num: roman(sections.len()),
                title: "Global".to_owned(),
                rows: global,
                notice: None,
                groups: Vec::new(),
            });
            for view in &snap.projects {
                let section = project_section(
                    snap,
                    view,
                    &present,
                    format!("project-{}", view.project),
                    roman(sections.len()),
                    view.project.to_string(),
                    true,
                );
                if !section.rows.is_empty() {
                    total += section.rows.len();
                    sections.push(section);
                }
            }
        }
        ViewScope::Global | ViewScope::Project(_) => {
            if let Some(view) = project_view(snap, &scope.as_scope()) {
                let section = project_section(
                    snap,
                    view,
                    &present,
                    "project".to_owned(),
                    "I".to_owned(),
                    "This project".to_owned(),
                    false,
                );
                total += section.rows.len();
                sections.push(section);
            }
            let global: Vec<SkillRow> = snap
                .catalog
                .skills
                .iter()
                .filter(|s| s.home.scope() == Scope::Global)
                .map(|s| global_row(snap, s, &present))
                .collect();
            total += global.len();
            sections.push(SkillSection {
                id: "global".to_owned(),
                num: roman(sections.len()),
                title: "Global".to_owned(),
                rows: global,
                notice: None,
                groups: Vec::new(),
            });
        }
    }

    // Outside Mixtape and Agent & tool skills come from `crate::import::skills_outside`.
    for s in &mut sections {
        s.rows.retain(|r| row_matches_query(r, q));
    }
    SkillsList {
        sections,
        total,
        q: q.to_owned(),
        attention: false,
        attention_count: 0,
        select: false,
        agents: Vec::new(),
        destinations: Vec::new(),
        back: "/skills".to_owned(),
        back_enc: "%2Fskills".to_owned(),
        attention_href: String::new(),
        select_href: String::new(),
        new_href: String::new(),
        drawer_query: String::new(),
    }
}

/// The Skills page as the library shows it: [`skills`] plus sources, conflicts, the
/// Needs attention filter and what the Select bar offers.
#[must_use]
pub fn skills_library(
    snap: &Snapshot,
    scope: &ViewScope,
    q: &str,
    attention: bool,
    select: bool,
) -> SkillsList {
    let mut list = skills(snap, scope, q);
    list.attention_count = crate::library::decorate(snap, &mut list.sections, attention);
    list.attention = attention;
    list.select = select;
    let mut agents = vec![Choice {
        value: String::new(),
        label: "every agent".to_owned(),
        checked: true,
        disabled: false,
    }];
    agents.extend(present_agents(snap).into_iter().map(|k| Choice {
        value: k.id().to_owned(),
        label: k.display_name().to_owned(),
        checked: false,
        disabled: false,
    }));
    list.agents = agents;
    list.destinations = crate::library::destinations(snap);
    let scope_param = match scope {
        ViewScope::All => Some("scope=all".to_owned()),
        ViewScope::Global => None,
        ViewScope::Project(p) => Some(format!("scope={p}")),
    };
    let href = |attention: bool, select: bool, q: &str| {
        let mut query = Vec::new();
        if let Some(sp) = &scope_param {
            query.push(sp.clone());
        }
        if !q.trim().is_empty() {
            query.push(format!("q={}", crate::library::pct(q.trim())));
        }
        if attention {
            query.push("attention=1".to_owned());
        }
        if select {
            query.push("select=1".to_owned());
        }
        if query.is_empty() {
            "/skills".to_owned()
        } else {
            format!("/skills?{}", query.join("&"))
        }
    };
    list.drawer_query = [
        scope_param.clone(),
        attention.then(|| "attention=1".to_owned()),
    ]
    .into_iter()
    .flatten()
    .collect::<Vec<_>>()
    .join("&");
    list.back = href(attention, false, "");
    list.back_enc = crate::library::pct(&list.back);
    list.attention_href = href(!attention, select, q);
    list.select_href = href(attention, !select, q);
    list.new_href = scope.project().map_or_else(
        || "/skills/new".to_owned(),
        |p| format!("/skills/new?scope={p}"),
    );
    list
}

/// Default copy slug for the Duplicate form, guaranteed to be a valid <= 64 char slug.
#[must_use]
pub fn default_copy_slug(name: &str) -> String {
    let mut base = String::new();
    let mut prev_dash = false;
    for ch in name.chars() {
        let lower = ch.to_ascii_lowercase();
        if lower.is_ascii_alphanumeric() {
            base.push(lower);
            prev_dash = false;
        } else if !base.is_empty() && !prev_dash {
            base.push('-');
            prev_dash = true;
        }
    }
    while base.ends_with('-') {
        base.pop();
    }
    if base.len() > 59 {
        base.truncate(59);
        while base.ends_with('-') {
            base.pop();
        }
    }
    if base.is_empty() {
        "copy".to_owned()
    } else {
        format!("{base}-copy")
    }
}

/// Rewrites the top-level `name:` line inside YAML frontmatter, leaving everything else
/// (other frontmatter fields and the markdown body) byte-for-byte intact.
#[must_use]
pub(crate) fn rewrite_frontmatter_name(raw: &str, new_name: &str) -> String {
    let Some(rest) = raw
        .strip_prefix("---\n")
        .or_else(|| raw.strip_prefix("---\r\n"))
    else {
        return raw.to_owned();
    };
    let open_len = raw.len() - rest.len();
    let open = &raw[..open_len];
    let mut out = String::with_capacity(raw.len() + new_name.len());
    out.push_str(open);
    let mut pos = 0;
    let mut replaced = false;
    while pos < rest.len() {
        let line_end = rest[pos..].find('\n').map_or(rest.len(), |i| pos + i + 1);
        let line = &rest[pos..line_end];
        let trimmed = line.trim_end_matches(['\r', '\n']);
        if trimmed == "---" {
            out.push_str(&rest[pos..]);
            return out;
        }
        if !replaced && line.starts_with("name:") {
            let eol = &line[trimmed.len()..];
            out.push_str("name: ");
            out.push_str(new_name);
            out.push_str(eol);
            replaced = true;
        } else {
            out.push_str(line);
        }
        pos = line_end;
    }
    // Unclosed frontmatter: leave untouched.
    raw.to_owned()
}

#[derive(Debug)]
pub struct SkillDetail {
    pub home: String,
    pub name: String,
    pub copy_slug: String,
    pub description: String,
    pub declared_name: Option<String>,
    pub lives_in: String,
    pub path: String,
    pub tool_tag: Option<String>,
    pub source: Option<String>,
    pub github_url: Option<String>,
    pub author: Option<String>,
    pub homepage: Option<String>,
    pub files: Vec<String>,
    pub requires: Vec<String>,
    pub machines: SkillMachines,
    pub agents: Vec<AgentState>,
    pub body_html: String,
    pub raw_markdown: String,
    pub risk: Risk,
}

/// Returns missing required tool/path names reported by `client` for `skill_name`.
///
/// Returns `None` when `requires` is empty (so project skills or skills without `requires`
/// never inherit a same-named global skill's missing-tool report). Prefers
/// [`mixtape_core::distribution::Report::missing_requires`] (which stays populated even
/// when `MachineMode::On` keeps the skill installed), falling back to parsing
/// `ProblemKind::SkillSkipped` for older `mxtp` clients.
fn reported_missing_tools(
    client: &crate::clients::Client,
    skill_name: &str,
    requires: &[String],
) -> Option<Vec<String>> {
    if requires.is_empty() {
        return None;
    }
    let rep = client.report.as_ref()?;
    if let Some(tools) = rep.missing_requires.get(skill_name)
        && !tools.is_empty()
    {
        return Some(tools.clone());
    }
    let marker = "skipped here: requires ";
    for p in &rep.problem_items {
        let matches_skill = matches!(
            &p.kind,
            mixtape_core::distribution::ProblemKind::SkillSkipped { name } if name == skill_name
        );
        if !matches_skill {
            continue;
        }
        if let Some((_, rest)) = p.text.split_once(marker) {
            let trimmed = rest
                .trim()
                .strip_suffix("(not installed)")
                .unwrap_or(rest)
                .trim();
            let tools: Vec<String> = trimmed
                .split(',')
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToOwned::to_owned)
                .collect();
            return Some(if tools.is_empty() {
                requires.to_vec()
            } else {
                tools
            });
        }
    }
    None
}

struct MachineInfo {
    name: String,
    hub: bool,
    has_report: bool,
    missing_tools: Vec<String>,
}

/// Paired machines deduplicated case-insensitively by machine name.
fn paired_machine_infos(
    clients: &[crate::clients::Client],
    hub: &str,
    skill_name: &str,
    requires: &[String],
) -> Vec<MachineInfo> {
    let mut out: Vec<MachineInfo> = Vec::new();
    for c in clients {
        let missing = reported_missing_tools(c, skill_name, requires);
        let has_report = c.report.is_some();
        if let Some(existing) = out
            .iter_mut()
            .find(|m| m.name.eq_ignore_ascii_case(&c.machine))
        {
            existing.has_report |= has_report;
            if let Some(tools) = missing {
                for t in tools {
                    if !existing.missing_tools.iter().any(|x| x == &t) {
                        existing.missing_tools.push(t);
                    }
                }
            }
        } else {
            out.push(MachineInfo {
                name: c.machine.clone(),
                hub: !hub.is_empty() && c.machine.eq_ignore_ascii_case(hub),
                has_report,
                missing_tools: missing.unwrap_or_default(),
            });
        }
    }
    out
}

fn missing_tools_subtitle(missing: &[String]) -> String {
    if missing.iter().any(|t| t.contains('/') || t.contains('~')) {
        format!("Missing {}", missing.join(", "))
    } else {
        format!("{} not installed", missing.join(", "))
    }
}

/// Whether the hub machine itself should receive `skill_name` according to `placement`
/// and the hub machine's latest client report.
#[must_use]
pub fn hub_receives_skill(
    placement: &Placement,
    skill_name: &str,
    requires: &[String],
    clients: &[crate::clients::Client],
    hub: &str,
) -> bool {
    if hub.is_empty() {
        return true;
    }
    match placement.machine_mode(hub) {
        MachineMode::Off => false,
        MachineMode::On => true,
        MachineMode::Auto => !clients.iter().any(|c| {
            c.machine.eq_ignore_ascii_case(hub)
                && reported_missing_tools(c, skill_name, requires).is_some()
        }),
    }
}

fn build_machine_row(
    info: MachineInfo,
    placement: &Placement,
    requires: &[String],
) -> SkillMachineRow {
    match placement.machine_mode(&info.name) {
        MachineMode::Off => SkillMachineRow {
            name: info.name,
            hub: info.hub,
            active: false,
            mode: "off",
            next_mode: "auto",
            flip_on_value: "off",
            flip_off_value: "auto",
            subtitle: Some("Turned off".to_owned()),
        },
        MachineMode::On => {
            if !requires.is_empty() && !info.missing_tools.is_empty() {
                SkillMachineRow {
                    name: info.name,
                    hub: info.hub,
                    active: true,
                    mode: "on",
                    next_mode: "auto",
                    flip_on_value: "auto",
                    flip_off_value: "on",
                    subtitle: Some(format!("On without {}", info.missing_tools.join(", "))),
                }
            } else {
                SkillMachineRow {
                    name: info.name,
                    hub: info.hub,
                    active: true,
                    mode: "on",
                    next_mode: "off",
                    flip_on_value: "off",
                    flip_off_value: "auto",
                    subtitle: (!requires.is_empty() && !info.has_report)
                        .then(|| "Waiting for first sync".to_owned()),
                }
            }
        }
        MachineMode::Auto if !info.missing_tools.is_empty() => SkillMachineRow {
            name: info.name,
            hub: info.hub,
            active: false,
            mode: "auto",
            next_mode: "on",
            flip_on_value: "auto",
            flip_off_value: "on",
            subtitle: Some(missing_tools_subtitle(&info.missing_tools)),
        },
        MachineMode::Auto if !info.has_report => SkillMachineRow {
            name: info.name,
            hub: info.hub,
            active: true,
            mode: "auto",
            next_mode: "off",
            flip_on_value: "off",
            flip_off_value: "auto",
            subtitle: Some("Waiting for first sync".to_owned()),
        },
        MachineMode::Auto => SkillMachineRow {
            name: info.name,
            hub: info.hub,
            active: true,
            mode: "auto",
            next_mode: "off",
            flip_on_value: "off",
            flip_off_value: "auto",
            subtitle: None,
        },
    }
}

/// Builds the skill detail sidebar's `Machines` disclosure view model (Option C — Smart Hybrid).
#[must_use]
pub fn skill_machines(
    placement: &Placement,
    skill_name: &str,
    requires: &[String],
    clients: &[crate::clients::Client],
    hub: &str,
    open_requested: bool,
) -> SkillMachines {
    let rows: Vec<SkillMachineRow> = paired_machine_infos(clients, hub, skill_name, requires)
        .into_iter()
        .map(|info| build_machine_row(info, placement, requires))
        .collect();

    let n = rows.len();
    let active_count = rows.iter().filter(|r| r.active).count();
    let has_overrides = placement.has_machine_overrides();
    let has_exception = has_overrides || active_count < n;
    let show = n >= 2 || (n == 1 && has_exception);
    let open = has_exception || open_requested;
    let summary = if n == 1 {
        if active_count == 0 {
            "Off".to_owned()
        } else {
            "On".to_owned()
        }
    } else if active_count == n {
        format!("All {n}")
    } else if active_count == 0 {
        "Off on all".to_owned()
    } else {
        format!("{active_count} of {n}")
    };
    let helper = match requires {
        [] => "New machines get this automatically.".to_owned(),
        [one] => format!("Turns on automatically where {one} is installed."),
        _ => "Turns on automatically where required tools are installed.".to_owned(),
    };
    let reset_label = if !has_overrides {
        None
    } else if requires.is_empty() {
        Some("Use on all machines")
    } else {
        Some("Reset to automatic")
    };

    SkillMachines {
        show,
        open,
        summary,
        rows,
        helper,
        reset_label,
        has_overrides,
    }
}

fn placement_for_row<'a>(placements: &'a Placements, row: &SkillRow) -> Option<&'a Placement> {
    if row.home.is_empty() {
        return None;
    }
    let slug = Slug::new(row.name.as_str()).ok()?;
    let home = match row.home.as_str() {
        "private" => SkillHome::Private,
        "public" => SkillHome::Public,
        proj => SkillHome::Project(Slug::new(proj).ok()?),
    };
    Some(placements.of(&home, &slug))
}

fn row_machine_meta(
    n: usize,
    on_names: &[String],
    off_names: &[String],
    off_missing_names: &[String],
    missing_tools_unique: &[String],
) -> Option<SkillMachineMeta> {
    if n == 0 || on_names.len() == n {
        None
    } else if n >= 2 {
        if on_names.is_empty() {
            Some(SkillMachineMeta {
                text: "Off on all machines".to_owned(),
                title: format!("Off on all {n} machines"),
            })
        } else {
            Some(SkillMachineMeta {
                text: format!("{} of {n} machines", on_names.len()),
                title: format!(
                    "On {}; off on {}",
                    on_names.join(", "),
                    off_names.join(", ")
                ),
            })
        }
    } else if !off_missing_names.is_empty() {
        let text = if missing_tools_unique.len() == 1 {
            format!("Missing {}", missing_tools_unique[0])
        } else {
            format!("Missing {} tools", missing_tools_unique.len())
        };
        Some(SkillMachineMeta {
            text,
            title: format!(
                "{} on {}",
                missing_tools_subtitle(missing_tools_unique),
                off_missing_names[0]
            ),
        })
    } else {
        Some(SkillMachineMeta {
            text: "Turned off".to_owned(),
            title: format!("Turned off on {}", off_names[0]),
        })
    }
}

fn build_row_machine_copy(
    placement: &Placement,
    skill_name: &str,
    requires: &[String],
    href: Option<&str>,
    clients: &[crate::clients::Client],
    hub: &str,
) -> (Option<SkillMachineMeta>, Option<SkillDrawerMachines>) {
    let infos = paired_machine_infos(clients, hub, skill_name, requires);
    let n = infos.len();
    let mut on_names = Vec::new();
    let mut off_names = Vec::new();
    let mut off_missing_names = Vec::new();
    let mut missing_tools_unique: Vec<String> = Vec::new();

    for info in &infos {
        match placement.machine_mode(&info.name) {
            MachineMode::Off => off_names.push(info.name.clone()),
            MachineMode::Auto if !info.missing_tools.is_empty() => {
                off_names.push(info.name.clone());
                off_missing_names.push(info.name.clone());
                for t in &info.missing_tools {
                    if !missing_tools_unique.iter().any(|x| x == t) {
                        missing_tools_unique.push(t.clone());
                    }
                }
            }
            MachineMode::On | MachineMode::Auto => on_names.push(info.name.clone()),
        }
    }

    let manage = href.map(|h| format!("{h}?open=machines#machines"));
    let meta = row_machine_meta(
        n,
        &on_names,
        &off_names,
        &off_missing_names,
        &missing_tools_unique,
    );

    let drawer = if n > 0 && on_names.len() < n {
        if !on_names.is_empty() {
            let detail = (!off_missing_names.is_empty()).then(|| {
                format!(
                    "{} on {}",
                    missing_tools_subtitle(&missing_tools_unique),
                    off_missing_names.join(", ")
                )
            });
            Some(SkillDrawerMachines {
                headline: format!("On {} of {n} machines", on_names.len()),
                detail,
                manage_href: manage,
            })
        } else if !off_missing_names.is_empty() {
            let headline = if n == 1 {
                format!("Off on {}", off_names[0])
            } else {
                "Off on all machines".to_owned()
            };
            Some(SkillDrawerMachines {
                headline,
                detail: Some(missing_tools_subtitle(&missing_tools_unique)),
                manage_href: manage,
            })
        } else {
            let headline = if n == 1 {
                format!("Turned off on {}", off_names[0])
            } else {
                "Turned off on all machines".to_owned()
            };
            Some(SkillDrawerMachines {
                headline,
                detail: None,
                manage_href: manage,
            })
        }
    } else if !requires.is_empty() {
        Some(SkillDrawerMachines {
            headline: format!("Requires {}", requires.join(", ")),
            detail: None,
            manage_href: (n > 0 && placement.has_machine_overrides())
                .then_some(manage)
                .flatten(),
        })
    } else {
        None
    };

    (meta, drawer)
}

/// Populates per-machine status (`machine_meta` and `drawer_machines`) on each row of a
/// [`SkillsList`] from `placements` and paired `clients`. When the hub machine itself does
/// not receive a skill (either skipped via `requires` or turned off via `machines-off`),
/// suppresses bogus local missing-agent flags/reasons AND clears stale leftover agent marks
/// so no single-agent icon appears for a skill excluded on the hub machine. Always keeps
/// `list.attention_count` identical to the rows needing attention in the current scope.
pub fn annotate_skill_machines(
    list: &mut SkillsList,
    placements: &Placements,
    clients: &[crate::clients::Client],
    hub: &str,
) {
    let apply = |row: &mut SkillRow| {
        let Some(placement) = placement_for_row(placements, row) else {
            return;
        };
        let is_project = !matches!(row.home.as_str(), "private" | "public");
        let machine_requires: &[String] = if is_project { &[] } else { &row.requires };
        if !hub_receives_skill(placement, &row.name, machine_requires, clients, hub) {
            row.marks.clear();
            row.all = false;
            if row.flag.starts_with("Not in ") || row.flag == "No agent has it" {
                let cleared = std::mem::take(&mut row.flag);
                row.missing.clear();
                row.reasons.retain(|r| r != &cleared);
            }
        }
        let (meta, drawer) = build_row_machine_copy(
            placement,
            &row.name,
            machine_requires,
            row.href.as_deref(),
            clients,
            hub,
        );
        row.machine_meta = meta;
        row.drawer_machines = drawer;
    };
    for sec in &mut list.sections {
        for r in &mut sec.rows {
            apply(r);
        }
        for g in &mut sec.groups {
            for r in &mut g.rows {
                apply(r);
            }
        }
        if list.attention {
            sec.rows.retain(|r| !r.reasons.is_empty());
            for g in &mut sec.groups {
                g.rows.retain(|r| !r.reasons.is_empty());
            }
            sec.groups.retain(|g| !g.rows.is_empty());
        }
    }
    list.attention_count = list
        .sections
        .iter()
        .flat_map(SkillSection::all_rows)
        .filter(|r| !r.reasons.is_empty())
        .count();
}

#[must_use]
pub fn skill_detail(snap: &Snapshot, home: &str, name: &str) -> Option<SkillDetail> {
    let skill = snap
        .catalog
        .skills
        .iter()
        .find(|s| s.home.key() == home && s.name.as_str() == name)?;
    let present = present_agents(snap);
    let agents = match &skill.home {
        SkillHome::Project(p) => {
            let view = snap.projects.iter().find(|v| &v.project == p);
            let have = view.map_or_else(Vec::new, |v| project_have(v, name, &present));
            agent_states(&have, &present)
        }
        _ => global_row(snap, skill, &present).agents,
    };
    let (tool_tag, display_source, author, homepage) = provenance_for(snap, skill);
    Some(SkillDetail {
        home: skill.home.key().to_owned(),
        name: skill.name.to_string(),
        copy_slug: default_copy_slug(skill.name.as_str()),
        description: skill.description.clone(),
        declared_name: skill.declared_name.clone(),
        lives_in: match &skill.home {
            SkillHome::Private => "Global, private".to_owned(),
            SkillHome::Public => "Global, public".to_owned(),
            SkillHome::Project(p) => format!("The {p} repo"),
        },
        path: skill.path.clone(),
        tool_tag,
        source: display_source,
        github_url: snap
            .library
            .github_url(&skill.home, skill.name.as_str())
            .map(str::to_owned),
        author,
        homepage,
        files: skill.files.clone(),
        requires: skill.requires.clone(),
        machines: SkillMachines::default(),
        agents,
        body_html: markdown::render(&skill.body, &memory_names(&snap.catalog)),
        raw_markdown: skill.body.raw().as_str().to_owned(),
        risk: Risk::for_item(
            &skill.flags,
            crate::flag_acks::skill_key(&skill.home, &skill.name),
            format!("/skills/{}/{}", skill.home.key(), skill.name),
            &snap.dismissed_flags,
        ),
    })
}
