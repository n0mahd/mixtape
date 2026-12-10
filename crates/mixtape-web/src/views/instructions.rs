//! Instructions list, detail, own-file rows, and Claude AGENTS.md option views.

use std::collections::BTreeMap;

use mixtape_core::catalog::ClaudeAgentsMd;
use mixtape_core::kernel::{HarnessKind, Scope, Slug};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_harness::instructions::claude_choice;
use mixtape_harness::readers::{Access, HomeFile, home_access, project_access};

use super::page::{Choice, ViewScope};
use super::risk::Risk;
use super::{
    AgentMark, AgentState, Snapshot, join_names, marks, memory_names, present_agents, roman, short,
};
use crate::instructions_manage::{InstructionFacts, PROJECT_FILES, ProjectFacts};
use crate::markdown;

#[derive(Debug)]
pub struct InstructionRow {
    pub name: String,
    /// Shown on the row when viewing `All` scope (`"Global"` or the project name); empty otherwise.
    pub scope_label: String,
    pub href: String,
    pub marks: Vec<AgentMark>,
    pub flag: String,
    pub lines: usize,
    /// What the content scanner found; empty when nothing.
    pub risk: Risk,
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
    pub icon: &'static str,
    pub agent: &'static str,
    pub shown: String,
    pub note: String,
    pub lines: usize,
    pub href: String,
}

/// Claude Code's AGENTS.md option.
#[derive(Debug)]
pub struct ClaudeOption {
    pub num: String,
    pub choices: Vec<Choice>,
    /// What this machine's settings say, when it differs from the owner's choice.
    pub note: String,
}

#[derive(Debug)]
pub struct InstructionsList {
    pub sections: Vec<InstructionSection>,
    pub own_num: String,
    pub own: Vec<OwnRow>,
    pub claude: Option<ClaudeOption>,
    pub files: usize,
}

fn lines_of(text: &str) -> usize {
    text.lines().count()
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

/// One file's row. `delivered` as [`Snapshot::delivered`]: before this machine has applied
/// an update, an agent not reading the file yet is no problem worth a flag.
fn reach_row(
    name: &str,
    href: String,
    reach: &[(HarnessKind, Access)],
    present: &[HarnessKind],
    lines: usize,
    delivered: bool,
) -> InstructionRow {
    let readers: Vec<HarnessKind> = reach
        .iter()
        .filter(|(_, a)| a.reads())
        .map(|(k, _)| *k)
        .collect();
    let skipped: Vec<HarnessKind> = reach
        .iter()
        .filter(|(_, a)| !a.reads())
        .map(|(k, _)| *k)
        .collect();
    let (marks, _) = marks(&readers, present);
    InstructionRow {
        name: name.to_owned(),
        scope_label: String::new(),
        href,
        marks,
        flag: if !delivered {
            String::new()
        } else if readers.is_empty() {
            "No agent reads it".to_owned()
        } else if skipped.is_empty() {
            String::new()
        } else {
            format!("Not read by {}", join_names(&skipped))
        },
        lines,
        risk: Risk::default(),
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
    snap.catalog
        .instructions
        .iter()
        .find(|f| f.scope == Scope::Project(project.clone()) && f.file_name == name)
        .map(|f| f.body.raw().as_str())
}

fn project_instructions(
    snap: &Snapshot,
    project: &Slug,
    present: &[HarnessKind],
    facts: &InstructionFacts,
    num: String,
    title: String,
    label_scope: bool,
) -> InstructionSection {
    let pf = facts.projects.get(project).cloned().unwrap_or_default();
    let setting = facts.claude.effective();
    let rows = crate::instructions_manage::listed(&pf)
        .iter()
        .map(|name| {
            let reach = project_reach(present, &pf, name, setting);
            let lines = project_text(snap, project, name, &pf).map_or(0, lines_of);
            let href = format!("/instructions/{project}/{name}");
            let mut row = reach_row(name, href, &reach, present, lines, snap.delivered);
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
    let rows: Vec<InstructionRow> = snap
        .catalog
        .instructions
        .iter()
        .filter(|f| f.scope == Scope::Global)
        .map(|f| {
            let href = format!("/instructions/global/{}", f.file_name);
            let lines = lines_of(f.body.raw().as_str());
            let mut row = reach_row(
                &f.file_name,
                href.clone(),
                &reach,
                present,
                lines,
                snap.delivered,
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

/// Agents on this machine whose home file has text of its own.
fn own_rows(present: &[HarnessKind], facts: &InstructionFacts) -> Vec<OwnRow> {
    present
        .iter()
        .filter_map(|&k| {
            let home = facts.homes.get(&k)?;
            let text = home.own_text.as_deref()?;
            let imports = home
                .files
                .values()
                .any(|f| matches!(f, HomeFile::ImportsGlobal { .. }));
            Some(OwnRow {
                icon: crate::assets::agent_mark(k),
                agent: short(k),
                shown: home.shown.clone(),
                note: if imports {
                    "Imports Global and has text of its own".to_owned()
                } else {
                    "Its own text, not Global".to_owned()
                },
                lines: lines_of(text),
                href: format!("/instructions/global/{}/use-global", k.id()),
            })
        })
        .collect()
}

fn claude_option(facts: &InstructionFacts, num: String) -> ClaudeOption {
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
    let own = if show_global_extras {
        own_rows(&present, facts)
    } else {
        Vec::new()
    };
    let own_num = roman(sections.len());
    let claude = (show_global_extras && present.contains(&HarnessKind::ClaudeCode))
        .then(|| claude_option(facts, roman(sections.len() + usize::from(!own.is_empty()))));
    InstructionsList {
        sections,
        own_num,
        own,
        claude,
        files,
    }
}

#[derive(Debug)]
pub struct InstructionDetail {
    pub title: String,
    pub path: String,
    /// Installed agents on this machine, shown directly.
    pub agents: Vec<AgentState>,
    /// Agents not installed on this machine, collapsed by default.
    pub uninstalled: Vec<AgentState>,
    pub body_html: String,
    pub raw_markdown: String,
    pub actions: Vec<ActionLink>,
    /// The hub's editor can open it (it is in git).
    pub editable: bool,
    pub risk: Risk,
}

fn states_split(
    present: &[HarnessKind],
    reach: &[(HarnessKind, Access)],
    words: impl Fn(HarnessKind, &Access) -> String,
) -> (Vec<AgentState>, Vec<AgentState>) {
    let mut installed = Vec::new();
    let mut uninstalled = Vec::new();
    for k in HarnessKind::agents() {
        let is_present = present.contains(&k);
        let (state, class) = match reach.iter().find(|(r, _)| *r == k) {
            _ if !is_present => ("not set up here".to_owned(), "muted"),
            Some((_, a)) => (words(k, a), if a.reads() { "ok" } else { "warn" }),
            None => ("not set up here".to_owned(), "muted"),
        };
        let entry = AgentState {
            icon: crate::assets::agent_mark(k),
            name: short(k),
            state,
            class,
        };
        if is_present {
            installed.push(entry);
        } else {
            uninstalled.push(entry);
        }
    }
    (installed, uninstalled)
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
        let f = snap
            .catalog
            .instructions
            .iter()
            .find(|f| f.scope == Scope::Global && f.file_name == file)?;
        let reach = global_reach(&present, facts);
        let (agents, uninstalled) = states_split(&present, &reach, |k, a| {
            crate::instructions_manage::home_words(
                a,
                &facts.homes.get(&k).cloned().unwrap_or_default(),
            )
        });
        let actions = snap
            .projects
            .iter()
            .map(|p| ActionLink {
                label: format!("Copy to {}", p.project),
                href: format!("/instructions/{}/AGENTS.md/from-global", p.project),
            })
            .collect();
        return Some(InstructionDetail {
            title: format!("Global {}", f.file_name),
            path: f.path.clone(),
            agents,
            uninstalled,
            body_html: markdown::render(&f.body, &memory),
            raw_markdown: f.body.raw().as_str().to_owned(),
            actions,
            editable: true,
            risk: Risk::for_item(
                &f.flags,
                crate::flag_acks::instruction_key(&f.scope, &f.file_name),
                format!("/instructions/global/{}", f.file_name),
                &snap.dismissed_flags,
            ),
        });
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
    let (agents, uninstalled) = states_split(&present, &reach, |_, a| {
        crate::instructions_manage::project_words(a, name)
    });
    let mut actions = Vec::new();
    if name == "CLAUDE.md" {
        actions.push(ActionLink {
            label: if pf.present.contains_key("AGENTS.md") {
                "Merge into AGENTS.md".to_owned()
            } else {
                "Make it AGENTS.md".to_owned()
            },
            href: format!("/instructions/{project}/CLAUDE.md/to-agents"),
        });
    }
    actions.push(ActionLink {
        label: "Move to Global".to_owned(),
        href: format!("/instructions/{project}/{name}/to-global"),
    });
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
        agents,
        uninstalled,
        body_html: markdown::render(&Untrusted::new(Markdown(text.to_owned())), &memory),
        raw_markdown: text.to_owned(),
        actions,
        editable,
        risk: project_flags(snap, &project, name),
    })
}
