//! Memory list, Dreaming card, and memory note detail views.

use std::collections::BTreeSet;

use mixtape_core::catalog::{MemoryKind, MemoryPage};
use mixtape_core::kernel::{HarnessKind, Scope};

use super::page::Choice;
use super::risk::Risk;
use super::skills::default_copy_slug;
use super::{AgentMark, Snapshot, matches, memory_names, short};
use crate::markdown;

#[derive(Debug)]
pub struct MemoryRow {
    pub name: String,
    pub file: String,
    pub description: String,
    pub kind: String,
    pub kind_class: &'static str,
    pub host: String,
    pub href: String,
    /// When the note lives locally in an agent's folder (not in Mixtape yet).
    pub source: Option<AgentMark>,
    /// What the content scanner found; empty when nothing.
    pub risk: Risk,
}

#[derive(Debug)]
pub struct MemoryList {
    pub rows: Vec<MemoryRow>,
    pub total: usize,
    pub q: String,
    pub kinds: Vec<Choice>,
    pub hosts: Vec<Choice>,
    /// For a project: the agent whose notes these are.
    pub kept_by: Option<AgentMark>,
    pub project: Option<String>,
    pub select: bool,
    pub select_href: String,
    pub back: String,
}

impl MemoryList {
    /// Whether the owner has narrowed the list with a search query, kind or host filter.
    #[must_use]
    pub fn filtered(&self) -> bool {
        !self.q.trim().is_empty()
            || self.kinds.iter().any(|c| c.checked && c.value != "all")
            || self.hosts.iter().any(|c| c.checked && c.value != "all")
    }
}

const fn kind_class(kind: &MemoryKind) -> &'static str {
    match kind {
        MemoryKind::Unknown(_) => "warn",
        _ => "plain",
    }
}

pub(super) fn memory_href(m: &MemoryPage) -> String {
    match &m.scope {
        Scope::Global => format!("/memory/{}", m.name),
        Scope::Project(p) => format!("/memory/{}?scope={p}", m.name),
    }
}

fn memory_back_href(m: &MemoryPage) -> String {
    let name = crate::library::pct(&m.name);
    match &m.scope {
        Scope::Global => format!("/memory/{name}"),
        Scope::Project(p) => format!("/memory/{name}?scope={p}"),
    }
}

fn memory_list_href(scope: &Scope, q: &str, kind: &str, host: &str, select: bool) -> String {
    let mut query = Vec::new();
    if let Some(p) = scope.project() {
        query.push(format!("scope={p}"));
    }
    if !q.trim().is_empty() {
        query.push(format!("q={}", crate::library::pct(q.trim())));
    }
    if kind != "all" {
        query.push(format!("kind={}", crate::library::pct(kind)));
    }
    if host != "all" {
        query.push(format!("host={}", crate::library::pct(host)));
    }
    if select {
        query.push("select=1".to_owned());
    }
    if query.is_empty() {
        "/memory".to_owned()
    } else {
        format!("/memory?{}", query.join("&"))
    }
}

fn memory_risk(snap: &Snapshot, m: &MemoryPage) -> Risk {
    Risk::for_item(
        &m.flags,
        crate::flag_acks::memory_key(m),
        memory_back_href(m),
        &snap.dismissed_flags,
    )
}

#[must_use]
pub fn memory(
    snap: &Snapshot,
    scope: &Scope,
    q: &str,
    kind: &str,
    host: &str,
    select: bool,
) -> MemoryList {
    let pages: Vec<&MemoryPage> = snap
        .catalog
        .memory
        .iter()
        .filter(|m| &m.scope == scope)
        .collect();
    let kind_now = if kind.is_empty() { "all" } else { kind };
    let host_now = if host.is_empty() { "all" } else { host };
    let host_names: BTreeSet<&str> = pages
        .iter()
        .map(|m| m.host.as_str())
        .filter(|h| *h != "all")
        .collect();
    let mut hosts = vec![
        Choice {
            value: "all".into(),
            label: "All Hosts".into(),
            checked: host_now == "all",
            disabled: false,
        },
        Choice {
            value: "shared".into(),
            label: "Shared".into(),
            checked: host_now == "shared",
            disabled: false,
        },
    ];
    hosts.extend(host_names.into_iter().map(|h| Choice {
        value: h.to_owned(),
        label: h.to_owned(),
        checked: host_now == h,
        disabled: false,
    }));
    let kinds = ["all", "user", "feedback", "project", "reference", "untyped"]
        .iter()
        .map(|k| Choice {
            value: (*k).to_owned(),
            label: if *k == "all" {
                "All".to_owned()
            } else {
                (*k).to_owned()
            },
            checked: *k == kind_now,
            disabled: false,
        })
        .collect();
    let rows = pages
        .iter()
        .filter(|m| kind_now == "all" || m.kind.label() == kind_now)
        .filter(|m| match host_now {
            "all" => true,
            "shared" => m.host == "all",
            h => m.host == h,
        })
        .filter(|m| matches(q, &[&m.name, &m.description]))
        .map(|m| MemoryRow {
            name: m.name.clone(),
            file: m.file.clone(),
            description: m.description.clone(),
            kind: m.kind.label().to_owned(),
            kind_class: kind_class(&m.kind),
            host: if m.host == "all" {
                String::new()
            } else {
                m.host.clone()
            },
            href: memory_href(m),
            source: m.kept_by.map(|k| AgentMark {
                icon: crate::assets::agent_mark(k),
                label: match k {
                    HarnessKind::ClaudeCode => "Claude Code".to_owned(),
                    other => short(other).to_owned(),
                },
            }),
            risk: memory_risk(snap, m),
        })
        .collect();
    let select = select && scope.project().is_none();
    let all_kept_by = (!pages.is_empty() && pages.iter().all(|m| m.kept_by.is_some()))
        .then(|| pages.iter().find_map(|m| m.kept_by))
        .flatten();
    MemoryList {
        rows,
        total: pages.len(),
        q: q.to_owned(),
        kinds,
        hosts,
        kept_by: all_kept_by.map(|k| AgentMark {
            icon: crate::assets::agent_mark(k),
            label: format!("{}'s notes", short(k)),
        }),
        project: scope.project().map(ToString::to_string),
        select,
        select_href: memory_list_href(scope, q, kind_now, host_now, !select),
        back: memory_list_href(scope, q, kind_now, host_now, false),
    }
}

#[derive(Debug)]
pub struct DreamMachineChoice {
    pub value: String,
    pub label: String,
    pub checked: bool,
    pub installed_agents: String,
    pub missing_agents: String,
}

#[derive(Debug)]
pub struct DreamAgentChoice {
    pub value: &'static str,
    pub name: &'static str,
    pub label: String,
    pub checked: bool,
}

#[derive(Debug)]
pub struct DreamScopeRow {
    pub id: &'static str,
    pub field: &'static str,
    pub label: &'static str,
    pub desc: &'static str,
    pub mode_label: &'static str,
    pub options: Vec<Choice>,
}

#[derive(Debug)]
pub struct DreamRunView {
    pub date: String,
    pub mode: &'static str,
    pub machine: String,
    pub ok: bool,
    pub notes_delta: String,
    pub summary: String,
}

#[derive(Debug)]
pub struct DreamView {
    pub enabled: bool,
    pub any_scope_active: bool,
    pub scopes: Vec<DreamScopeRow>,
    pub scopes_summary: String,
    pub cadences: Vec<Choice>,
    pub uses_sessions: bool,
    pub session_threshold: u32,
    pub deep_interval_days: u32,
    pub machines: Vec<DreamMachineChoice>,
    pub agents: Vec<DreamAgentChoice>,
    pub agent_warning: Option<String>,
    pub last_run: Option<DreamRunView>,
    pub recent_runs: Vec<DreamRunView>,
}

fn dream_machine_agent_status(
    machine: &str,
    clients: &[crate::clients::Client],
    hub_machine: &str,
    hub_harnesses: &[mixtape_core::distribution::HarnessView],
) -> Vec<(mixtape_core::dream::DreamAgent, Option<bool>)> {
    use mixtape_core::dream::DreamAgent;

    let report = clients
        .iter()
        .find(|c| c.machine.eq_ignore_ascii_case(machine))
        .and_then(|c| c.report.as_ref());
    let is_hub = machine.eq_ignore_ascii_case(hub_machine);

    DreamAgent::ALL
        .into_iter()
        .map(|agent| {
            let kind = agent.harness_kind();
            let installed = if let Some(report) = report {
                report
                    .harnesses
                    .iter()
                    .find(|h| h.kind == kind)
                    .map(|h| h.present)
            } else if is_hub {
                hub_harnesses
                    .iter()
                    .find(|h| h.kind == kind)
                    .map(|h| h.present)
            } else {
                None
            };
            (agent, installed)
        })
        .collect()
}

fn dream_agent_choices(
    cfg: &mixtape_core::dream::DreamConfig,
    statuses: &[(mixtape_core::dream::DreamAgent, Option<bool>)],
) -> Vec<DreamAgentChoice> {
    statuses
        .iter()
        .map(|&(agent, installed)| {
            let label = match installed {
                Some(true) => format!("{} (installed)", agent.display_name()),
                Some(false) => format!("{} (not installed)", agent.display_name()),
                None => agent.display_name().to_owned(),
            };
            DreamAgentChoice {
                value: agent.id(),
                name: agent.display_name(),
                label,
                checked: cfg.agent == Some(agent),
            }
        })
        .collect()
}

type DreamAgentStatuses = Vec<(mixtape_core::dream::DreamAgent, Option<bool>)>;

fn dream_machine_choices(
    cfg: &mixtape_core::dream::DreamConfig,
    clients: &[crate::clients::Client],
    hub_machine: &str,
    hub_harnesses: &[mixtape_core::distribution::HarnessView],
) -> (
    Vec<DreamMachineChoice>,
    Option<(String, DreamAgentStatuses)>,
) {
    let mut machine_names: Vec<String> = Vec::new();
    for c in clients {
        if !machine_names
            .iter()
            .any(|m| m.eq_ignore_ascii_case(&c.machine))
        {
            machine_names.push(c.machine.clone());
        }
    }
    if let Some(chosen) = &cfg.machine
        && !machine_names.iter().any(|m| m.eq_ignore_ascii_case(chosen))
    {
        machine_names.push(chosen.clone());
    }
    machine_names.sort_by_key(|m| m.to_ascii_lowercase());

    let mut machines = vec![DreamMachineChoice {
        value: String::new(),
        label: "Manual only (no machine)".to_owned(),
        checked: cfg.machine.is_none(),
        installed_agents: String::new(),
        missing_agents: String::new(),
    }];
    let mut selected: Option<(String, DreamAgentStatuses)> = None;

    for name in machine_names {
        let checked = cfg
            .machine
            .as_deref()
            .is_some_and(|m| m.eq_ignore_ascii_case(&name));
        let statuses = dream_machine_agent_status(&name, clients, hub_machine, hub_harnesses);
        let installed_agents = statuses
            .iter()
            .filter_map(|&(agent, installed)| (installed == Some(true)).then_some(agent.id()))
            .collect::<Vec<_>>()
            .join(",");
        let missing_agents = statuses
            .iter()
            .filter_map(|&(agent, installed)| (installed == Some(false)).then_some(agent.id()))
            .collect::<Vec<_>>()
            .join(",");
        if checked {
            selected = Some((name.clone(), statuses));
        }
        machines.push(DreamMachineChoice {
            value: name.clone(),
            label: name,
            checked,
            installed_agents,
            missing_agents,
        });
    }

    (machines, selected)
}

fn dream_scope_rows(scopes: mixtape_core::dream::DreamScopes) -> Vec<DreamScopeRow> {
    use mixtape_core::dream::{DreamScope, DreamScopeMode};

    DreamScope::ALL
        .into_iter()
        .map(|scope| {
            let current = scopes.mode(scope);
            let (field, desc) = match scope {
                DreamScope::Memory => (
                    "scope_memory",
                    "Merges notes, fixes conflicts, and prunes stale facts.",
                ),
                DreamScope::Instructions => (
                    "scope_instructions",
                    "Updates global rules and trims outdated workarounds.",
                ),
                DreamScope::Skills => (
                    "scope_skills",
                    "Refines skill guides. Skills with scripts always go to Proposals.",
                ),
            };
            let options = DreamScopeMode::ALL
                .into_iter()
                .map(|m| Choice {
                    value: m.id().to_owned(),
                    label: m.label().to_owned(),
                    checked: m == current,
                    disabled: false,
                })
                .collect();
            DreamScopeRow {
                id: scope.id(),
                field,
                label: scope.label(),
                desc,
                mode_label: current.label(),
                options,
            }
        })
        .collect()
}

fn dream_run_view(r: &mixtape_core::dream::DreamRunReport) -> DreamRunView {
    let notes_delta = match (r.notes_before, r.notes_after) {
        (Some(before), Some(after)) => format!("{before} → {after} notes"),
        _ => String::new(),
    };
    DreamRunView {
        date: crate::edit::day(r.at),
        mode: r.mode.display_name(),
        machine: r.machine.clone(),
        ok: r.ok,
        notes_delta,
        summary: r.summary.clone(),
    }
}

/// Builds the Dreaming view for Settings → Dreaming (and the compact summary bar on `/memory`).
///
/// Takes `hub_harnesses` from `s.machine_facts()` (or `snap.harnesses` on `/memory`) so
/// Settings never reads the catalog.
#[must_use]
pub fn dream(
    cfg: &mixtape_core::dream::DreamConfig,
    clients: &[crate::clients::Client],
    runs: &[mixtape_core::dream::DreamRunReport],
    hub_machine: &str,
    hub_harnesses: &[mixtape_core::distribution::HarnessView],
) -> DreamView {
    use mixtape_core::dream::{DreamAgent, DreamCadence};

    let scopes = dream_scope_rows(cfg.scopes);
    let scopes_summary = format!(
        "Memory: {} · Instructions: {} · Skills: {}",
        cfg.scopes.memory.label(),
        cfg.scopes.instructions.label(),
        cfg.scopes.skills.label(),
    );

    let cadences = DreamCadence::ALL
        .into_iter()
        .map(|c| Choice {
            value: c.id().to_owned(),
            label: c.choice_label().to_owned(),
            checked: c == cfg.cadence,
            disabled: false,
        })
        .collect();

    let (machines, selected) = dream_machine_choices(cfg, clients, hub_machine, hub_harnesses);
    let (selected_machine_name, active_statuses) = match selected {
        Some((name, statuses)) => (Some(name), statuses),
        None => (
            None,
            DreamAgent::ALL
                .into_iter()
                .map(|agent| (agent, None))
                .collect(),
        ),
    };
    let agents = dream_agent_choices(cfg, &active_statuses);
    let agent_warning = selected_machine_name.and_then(|machine| {
        let agent = cfg.agent?;
        let installed = active_statuses
            .iter()
            .find(|(a, _)| *a == agent)
            .and_then(|(_, s)| *s);
        (installed == Some(false)).then(|| {
            format!(
                "{} isn't installed on {machine} — pick an installed agent or install it there.",
                agent.display_name()
            )
        })
    });

    let last_run = runs.first().map(dream_run_view);
    let recent_runs: Vec<DreamRunView> = runs.iter().skip(1).map(dream_run_view).collect();

    DreamView {
        enabled: cfg.enabled,
        any_scope_active: cfg.scopes.any_active(),
        scopes,
        scopes_summary,
        cadences,
        uses_sessions: cfg.cadence.uses_sessions(),
        session_threshold: cfg.session_threshold,
        deep_interval_days: cfg.deep_interval_days,
        machines,
        agents,
        agent_warning,
        last_run,
        recent_runs,
    }
}

#[derive(Debug)]
pub struct LinkRow {
    pub name: String,
    pub exists: bool,
}

#[derive(Debug)]
pub struct MemoryImport {
    pub key: String,
    pub scope: String,
    pub differs: bool,
    pub signin_href: String,
}

#[derive(Debug)]
pub struct MemoryDetail {
    pub name: String,
    pub copy_slug: String,
    pub file: String,
    pub can_delete: bool,
    pub source: Option<AgentMark>,
    pub import: Option<MemoryImport>,
    pub description: String,
    pub kind: String,
    pub kind_class: &'static str,
    pub host: String,
    pub path: String,
    pub links: Vec<LinkRow>,
    pub backlinks: Vec<String>,
    pub body_html: String,
    pub raw_markdown: String,
    pub risk: Risk,
}

#[must_use]
pub fn memory_detail(snap: &Snapshot, scope: &Scope, name: &str) -> Option<MemoryDetail> {
    let pages = &snap.catalog.memory;
    let page = pages.iter().find(|m| m.name == name && &m.scope == scope)?;
    let names = memory_names(&snap.catalog);
    let in_store = page.in_store() && crate::memory_ops::validate_memory_rel(&page.file);
    let source = (!in_store)
        .then_some(page.kept_by)
        .flatten()
        .map(|k| AgentMark {
            icon: crate::assets::agent_mark(k),
            label: match k {
                HarnessKind::ClaudeCode => "Claude Code".to_owned(),
                other => short(other).to_owned(),
            },
        });
    let import = if !in_store && let Scope::Project(proj) = &page.scope {
        snap.outside
            .memory
            .iter()
            .find(|g| &g.project == proj)
            .and_then(|g| {
                g.notes
                    .iter()
                    .find(|n| {
                        n.file == page.file
                            && !n.kept
                            && n.state != mixtape_fs::outside::NoteState::Same
                    })
                    .map(|n| MemoryImport {
                        key: n.key.clone(),
                        scope: proj.to_string(),
                        differs: n.state == mixtape_fs::outside::NoteState::Differs,
                        signin_href: crate::auth::signin_href(&format!(
                            "/memory/{}?scope={proj}",
                            crate::library::pct(&page.name)
                        )),
                    })
            })
    } else {
        None
    };
    Some(MemoryDetail {
        name: page.name.clone(),
        copy_slug: default_copy_slug(&page.name),
        file: page.file.clone(),
        can_delete: in_store,
        source,
        import,
        description: page.description.clone(),
        kind: page.kind.label().to_owned(),
        kind_class: kind_class(&page.kind),
        host: page.host.clone(),
        path: page.path.clone(),
        links: page
            .links
            .iter()
            .map(|l| LinkRow {
                name: l.clone(),
                exists: names.contains(l.as_str()),
            })
            .collect(),
        backlinks: pages
            .iter()
            .filter(|m| m.links.iter().any(|l| l == name))
            .map(|m| m.name.clone())
            .collect(),
        body_html: markdown::render(&page.body, &names),
        raw_markdown: page.body.raw().as_str().to_owned(),
        risk: memory_risk(snap, page),
    })
}
