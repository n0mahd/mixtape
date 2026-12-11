//! Skills list, library decoration, skill detail, and frontmatter/slug helpers.

use mixtape_core::catalog::{Skill, SkillHome};
use mixtape_core::distribution::ProjectView;
use mixtape_core::kernel::{HarnessKind, Scope};

use super::page::{Choice, ViewScope};
use super::risk::Risk;
use super::{
    AgentMark, AgentState, Snapshot, harness, join_names, marks, matches, memory_names,
    present_agents, roman, short,
};
use crate::markdown;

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
    /// Paired machines that skipped this skill because a required CLI/path wasn't installed.
    pub skipped_machines: Vec<String>,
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
        skipped_machines: Vec::new(),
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
                skipped_machines: Vec::new(),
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
    pub skipped_machines: Vec<String>,
    pub agents: Vec<AgentState>,
    pub body_html: String,
    pub raw_markdown: String,
    pub risk: Risk,
}

/// Paired machines whose latest report skipped `skill_name` because a `requires` CLI/path
/// wasn't installed there.
#[must_use]
pub fn skipped_machines_for_skill(
    clients: &[crate::clients::Client],
    skill_name: &str,
) -> Vec<String> {
    let mut out = Vec::new();
    for c in clients {
        let Some(rep) = &c.report else { continue };
        let skipped = rep.problem_items.iter().any(|p| {
            matches!(&p.kind, mixtape_core::distribution::ProblemKind::SkillSkipped { name } if name == skill_name)
                && p.text.contains("skipped here: requires ")
        });
        if skipped
            && !out
                .iter()
                .any(|m: &String| m.eq_ignore_ascii_case(&c.machine))
        {
            out.push(c.machine.clone());
        }
    }
    out
}

/// Populates per-machine `skipped_machines` on each row of a [`SkillsList`] from the
/// hub's paired clients. When the hub machine itself skipped a skill due to a missing
/// `requires` CLI, clears any `"Not in ..."` or `"No agent has it"` missing-agent flag
/// and reason so it isn't shown red or counted under Needs attention. Always keeps
/// `list.attention_count` identical to the rows needing attention in the current scope.
pub fn annotate_skill_skips(list: &mut SkillsList, clients: &[crate::clients::Client], hub: &str) {
    let apply = |row: &mut SkillRow| {
        if row.requires.is_empty() {
            return;
        }
        let skipped = skipped_machines_for_skill(clients, &row.name);
        if skipped.iter().any(|m| m.eq_ignore_ascii_case(hub))
            && (row.flag.starts_with("Not in ") || row.flag == "No agent has it")
        {
            let cleared = std::mem::take(&mut row.flag);
            row.missing.clear();
            row.reasons.retain(|r| r != &cleared);
        }
        row.skipped_machines = skipped;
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
        skipped_machines: Vec::new(),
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
