//! Home overview view models: tiles, problems, hook repairs, flagged items, and To review notices.

use std::collections::BTreeSet;

use mixtape_core::kernel::Scope;
use mixtape_core::scan::Flag;

use super::hooks::machines_problem;
use super::machines::{ClientMessage, reported_lines};
use super::memory::memory_href;
use super::page::stripe;
use super::risk::Risk;
use super::skills::claude_missing;
use super::{Snapshot, plural};

#[derive(Debug)]
pub struct Tile {
    pub stripe: &'static str,
    pub label: &'static str,
    pub count: usize,
    pub detail: String,
    pub href: &'static str,
}

#[derive(Debug)]
pub struct ProblemRow {
    pub path: String,
    pub message: String,
}

#[derive(Debug)]
pub struct Overview {
    pub tiles: Vec<Tile>,
    pub problems: Vec<ProblemRow>,
    pub notices: Vec<Notice>,
    /// Hooks that still call a script outside Mixtape (`hook_repair`).
    pub repairs: Vec<crate::hook_repair::RepairRow>,
    /// Items the content scanner flagged, first in To review: they are about safety.
    pub flagged: Vec<FlaggedItem>,
}

/// One flagged item in Home's To review.
#[derive(Debug, Clone)]
pub struct FlaggedItem {
    /// "Skill", "Memory note", "Instructions" or "Hook".
    pub what: &'static str,
    pub name: String,
    /// The flag in a few words: "Script or HTML and 2 more".
    pub summary: String,
    pub href: String,
}

/// Priority group for an item in Home's `To review` section.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum NoticeCategory {
    /// Background sync paused/failed or a passkey-signed update waiting to go out.
    Sync,
    /// Security flags, broken hooks, config problems, or agent incompatibilities.
    Attention,
    /// Incoming machine proposals, outside items to import, or held skill updates.
    Incoming,
}

#[derive(Debug, Clone)]
pub struct Notice {
    pub text: String,
    pub href: String,
    pub action: &'static str,
    pub category: NoticeCategory,
}

impl Overview {
    #[must_use]
    pub fn notices_in(&self, category: NoticeCategory) -> Vec<&Notice> {
        self.notices
            .iter()
            .filter(|n| n.category == category)
            .collect()
    }
}

/// Home's tiles and To review. `bringing_in`: Get started's second step is open and
/// leads to what is outside Mixtape, so To review doesn't list it too. `hub` and `clients`
/// are the hub machine's name and the paired clients, whose reports may hold notes to
/// bring in (decision 0089); `returning` names the clients that send their notes as
/// proposals, whose own lines say so instead.
#[must_use]
#[allow(clippy::too_many_arguments)]
pub fn overview(
    snap: &Snapshot,
    paired: &[String],
    this_machine: &Result<String, String>,
    bringing_in: bool,
    hub: &str,
    clients: &[crate::clients::Client],
    returning: &[String],
    pending: &crate::proposal_review::PendingNotes,
) -> Overview {
    let c = &snap.catalog;
    // A machine limit that holds a paired machine is the owner's choice working (the Hooks
    // page shows it); only one that holds none is something to review.
    let hook_problems = c.hooks.iter().filter_map(|h| {
        let why = machines_problem(h.manifest.machines.as_deref()?, paired)?;
        Some(ProblemRow {
            path: h.path.clone(),
            message: format!("{} {why}", h.name),
        })
    });
    Overview {
        repairs: crate::hook_repair::rows(&snap.outside, this_machine),
        tiles: tiles_with_remote(snap, hub, clients),
        problems: c
            .problems
            .iter()
            .map(|p| ProblemRow {
                path: p.path.clone(),
                message: p.message.clone(),
            })
            .chain(hook_problems)
            .collect(),
        notices: notices(snap, bringing_in, hub, clients, returning, pending),
        flagged: flagged_items(snap),
    }
}

/// One tile per stripe, in the logo's order; none while the hub holds and finds nothing.
#[cfg(test)]
pub(super) fn tiles(snap: &Snapshot) -> Vec<Tile> {
    tiles_with_remote(snap, "", &[])
}

#[allow(clippy::too_many_lines)]
fn tiles_with_remote(snap: &Snapshot, hub: &str, clients: &[crate::clients::Client]) -> Vec<Tile> {
    let c = &snap.catalog;
    let global_skills = c
        .skills
        .iter()
        .filter(|s| s.home.scope() == Scope::Global)
        .count();
    let project_skills = c.skills.len().saturating_sub(global_skills);
    let skills_detail = match (global_skills, project_skills) {
        (0, 0) => "None yet".to_owned(),
        (_, 0) => "Global only".to_owned(),
        (0, _) => "In projects only".to_owned(),
        (g, p) => format!("{g} global · {p} in projects"),
    };
    let has_global_instr = c.instructions.iter().any(|i| i.scope == Scope::Global);
    let instr_projects = c
        .instructions
        .iter()
        .filter_map(|i| i.scope.project())
        .collect::<BTreeSet<_>>()
        .len();
    let instr_detail = match (has_global_instr, instr_projects) {
        (false, 0) => "None yet".to_owned(),
        (true, 0) => "Global only".to_owned(),
        (false, 1) => "1 project".to_owned(),
        (false, p) => format!("{p} projects"),
        (true, 1) => "Global + 1 project".to_owned(),
        (true, p) => format!("Global + {p} projects"),
    };
    let store_memory = c.memory.iter().filter(|m| m.in_store()).count();
    let memory_detail = match store_memory {
        0 => "None yet".to_owned(),
        1 => "Note in Mixtape".to_owned(),
        _ => "Notes in Mixtape".to_owned(),
    };
    let found_hooks = crate::import::outside_hooks_count(snap)
        + super::hooks::remote_outside_hooks(hub, clients, c).len();
    let hooks_detail = match (c.hooks.len(), found_hooks) {
        (0, 0) => "None yet".to_owned(),
        (_, 0) => "In Mixtape".to_owned(),
        (0, f) => format!("{f} outside Mixtape"),
        (m, f) => format!("{m} in Mixtape · {f} outside"),
    };
    let local_mcp = c.mcp_servers.len();
    let hub_mcp = c.mcp_gateway.len();
    let servers = local_mcp + hub_mcp;
    let mcp_detail = match (hub_mcp, local_mcp) {
        (0, 0) => "None configured yet".to_owned(),
        (h, 0) => format!("{h} through the hub"),
        (0, l) => format!("{l} local"),
        (h, l) => format!("{h} through the hub · {l} local"),
    };
    let empty = c.skills.is_empty()
        && c.instructions.is_empty()
        && c.memory.is_empty()
        && c.hooks.is_empty()
        && found_hooks == 0
        && servers == 0;
    if empty {
        return Vec::new();
    }
    let has_projects = !snap.projects.is_empty();
    vec![
        Tile {
            label: "Skills",
            count: c.skills.len(),
            detail: skills_detail,
            href: if has_projects {
                "/skills?scope=all"
            } else {
                "/skills"
            },
            stripe: stripe("/skills"),
        },
        Tile {
            label: "Instructions",
            count: c.instructions.len(),
            detail: instr_detail,
            href: if has_projects {
                "/instructions?scope=all"
            } else {
                "/instructions"
            },
            stripe: stripe("/instructions"),
        },
        Tile {
            label: "Memory",
            count: store_memory,
            detail: memory_detail,
            href: "/memory",
            stripe: stripe("/memory"),
        },
        Tile {
            label: "Hooks",
            count: c.hooks.len() + found_hooks,
            detail: hooks_detail,
            href: "/hooks",
            stripe: stripe("/hooks"),
        },
        Tile {
            label: "MCP servers",
            count: servers,
            detail: mcp_detail,
            href: "/mcp",
            stripe: stripe("/mcp"),
        },
    ]
}

/// To review's links: what waits outside Mixtape (unless Get started leads there), notes
/// other machines hold that Mixtape doesn't, and project skills Claude can't use.
fn notices(
    snap: &Snapshot,
    bringing_in: bool,
    hub: &str,
    clients: &[crate::clients::Client],
    returning: &[String],
    pending: &crate::proposal_review::PendingNotes,
) -> Vec<Notice> {
    let mut notices = Vec::new();
    if !bringing_in {
        if let Some(text) = crate::tidy::offer(snap) {
            notices.push(Notice {
                text,
                href: "/skills/tidy".to_owned(),
                action: "Tidy up",
                category: NoticeCategory::Incoming,
            });
        }
        // Outside notes and the owner's own hooks wait for a decision: bring in or leave.
        let found = crate::home::Found::of(snap, pending);
        let projects = snap
            .outside
            .memory
            .iter()
            .filter(|p| {
                p.notes.iter().any(|n| {
                    !n.kept
                        && n.state == mixtape_fs::outside::NoteState::New
                        && !pending.contains(p.project.as_str(), &n.file, &p.shown)
                })
            })
            .count();
        notices.extend(notes_notice(hub, found.notes, projects));
        if found.hooks > 0 {
            notices.push(Notice {
                text: plural(found.hooks, "outside hook", "outside hooks"),
                href: "/hooks#outside".to_owned(),
                action: "Review",
                category: NoticeCategory::Incoming,
            });
        }
    }
    notices.extend(machine_notes(hub, clients, returning));
    notices.extend(machine_outside_hooks(hub, clients, &snap.catalog));
    for p in &snap.projects {
        let n = claude_missing(snap, p);
        if n > 0 {
            let text = if n == 1 {
                format!(
                    "1 of {}'s skills isn't linked for Claude yet — open to turn Claude on.",
                    p.project
                )
            } else {
                format!(
                    "{n} of {}'s skills aren't linked for Claude yet — open to turn Claude on.",
                    p.project
                )
            };
            notices.push(Notice {
                text,
                href: format!("/skills?scope={}", p.project),
                action: "Open",
                category: NoticeCategory::Attention,
            });
        }
    }
    notices
}

/// "2 notes on laptop aren't in Mixtape yet", or "33 notes across 4 projects on box …",
/// with Bring in; none for no notes.
pub(super) fn notes_notice(machine: &str, notes: usize, projects: usize) -> Option<Notice> {
    let text = match (notes, projects) {
        (0, _) => return None,
        (1, _) => format!("1 note on {machine} isn't in Mixtape yet"),
        (n, 0 | 1) => format!("{n} notes on {machine} aren't in Mixtape yet"),
        (n, p) => format!("{n} notes across {p} projects on {machine} aren't in Mixtape yet"),
    };
    Some(Notice {
        text,
        href: "/memory#outside".to_owned(),
        action: "Import",
        category: NoticeCategory::Incoming,
    })
}

/// Claude Code notes other paired machines report Mixtape doesn't hold yet, one line per
/// machine (every account on it together). These lines never show on Machines: they are
/// not faults (decision 0089). The hub's own machine is left out; its notes are counted
/// from the hub's own look ([`crate::home::Found`]). So is a client in `returning`: its
/// mxtp sends those notes as proposals, which have their own line
/// (`proposal_review::home_notices`).
fn machine_notes(
    hub: &str,
    clients: &[crate::clients::Client],
    returning: &[String],
) -> Vec<Notice> {
    let mut by_machine: Vec<(&str, usize, usize)> = Vec::new();
    for c in clients {
        if c.machine.eq_ignore_ascii_case(hub) || returning.contains(&c.id) {
            continue;
        }
        let Some(r) = &c.report else { continue };
        for line in reported_lines(r) {
            let ClientMessage::NotesToBringIn(n) = line.message else {
                continue;
            };
            match by_machine
                .iter_mut()
                .find(|(m, ..)| m.eq_ignore_ascii_case(&c.machine))
            {
                Some((_, notes, projects)) => {
                    *notes += n;
                    *projects += line.folders;
                }
                None => by_machine.push((&c.machine, n, line.folders)),
            }
        }
    }
    by_machine
        .into_iter()
        .filter_map(|(m, notes, projects)| notes_notice(m, notes, projects))
        .collect()
}

/// Outside hooks reported by other paired machines, one line per machine, routed to
/// `/hooks#outside` (never to `/machines`).
fn machine_outside_hooks(
    hub: &str,
    clients: &[crate::clients::Client],
    catalog: &mixtape_core::catalog::Catalog,
) -> Vec<Notice> {
    let mut by_machine: std::collections::BTreeMap<String, (String, usize)> =
        std::collections::BTreeMap::new();
    for row in super::hooks::remote_outside_hooks(hub, clients, catalog) {
        let key = row.machine.to_ascii_lowercase();
        let entry = by_machine.entry(key).or_insert_with(|| (row.machine, 0));
        entry.1 += 1;
    }
    by_machine
        .into_values()
        .map(|(machine, count)| Notice {
            text: format!(
                "{} on {machine}",
                plural(count, "outside hook", "outside hooks")
            ),
            href: "/hooks#outside".to_owned(),
            action: "Review",
            category: NoticeCategory::Incoming,
        })
        .collect()
}

/// Every actively flagged (non-dismissed) item in the store, for Home's To review and
/// `list_review_items`.
fn flagged_items(snap: &Snapshot) -> Vec<FlaggedItem> {
    let c = &snap.catalog;
    let dismissed = &snap.dismissed_flags;
    let item = |what: &'static str, name: String, flags: &[Flag], key: String, href: String| {
        (!flags.is_empty() && !dismissed.contains(&key)).then(|| FlaggedItem {
            what,
            name,
            summary: Risk::of(flags).summary,
            href,
        })
    };
    let skills = c.skills.iter().filter_map(|s| {
        item(
            "Skill",
            s.name.to_string(),
            &s.flags,
            crate::flag_acks::skill_key(&s.home, &s.name),
            format!("/skills/{}/{}", s.home.key(), s.name),
        )
    });
    let instructions = c.instructions.iter().filter_map(|f| {
        let (key, name) = match &f.scope {
            Scope::Global => ("global".to_owned(), format!("Global {}", f.file_name)),
            Scope::Project(p) => (p.to_string(), format!("{p} · {}", f.file_name)),
        };
        item(
            "Instructions",
            name,
            &f.flags,
            crate::flag_acks::instruction_key(&f.scope, &f.file_name),
            format!("/instructions/{key}/{}", f.file_name),
        )
    });
    let memory = c.memory.iter().filter_map(|m| {
        item(
            "Memory note",
            m.name.clone(),
            &m.flags,
            crate::flag_acks::memory_key(m),
            memory_href(m),
        )
    });
    let hooks = c.hooks.iter().filter_map(|h| {
        let sk = match &h.scope {
            Scope::Global => "global".to_owned(),
            Scope::Project(p) => p.to_string(),
        };
        item(
            "Hook",
            h.name.to_string(),
            &h.flags,
            crate::flag_acks::hook_key(&h.scope, &h.name),
            format!("/hooks?open={sk}/{}#hook-{sk}-{}", h.name, h.name),
        )
    });
    skills
        .chain(instructions)
        .chain(memory)
        .chain(hooks)
        .collect()
}
