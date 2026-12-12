//! Bringing things into Mixtape (decision 0027, `documents/skills.md` "Bringing things in"):
//! the Outside Mixtape parts of the Skills, Memory and Hooks pages, their row actions and
//! Bring all in, Leave it outside, and the page that compares two copies of a skill.
//!
//! Every action names its item by the key the page showed (`skill:~/.claude/skills/x`,
//! `memory:<folder>/<file>`, `hook:<config>#<fingerprint>`) and re-finds it in a fresh scan
//! of this machine, so no path from a request is ever opened. Each is one change through
//! [`crate::change::commit_change`]: a passkey session, the git lock, clean paths, one
//! commit per repo. Mixtape copies; mxtp later swaps the original for Mixtape's link on each
//! machine, and only where it is an exact copy.

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::sync::Arc;

use askama::Template;
use axum::Form;
use axum::extract::{Query, State};
use axum::http::HeaderMap;
use axum::response::{Html, IntoResponse, Response};
use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::library::{self, Tree};
use mixtape_fs::outside::{self, NoteState, Origin, OutsideHook, OutsideSkill};
use serde::Deserialize;

use crate::change::{self, Apply, ChangeError, Outcome, Owner, RepoChange};
use crate::views::{self, AgentMark, Page, Snapshot, plural};
use crate::{AppError, AppState};

const GONE: &str =
    "That item changed or is already in Mixtape. Reload the page; nothing was imported.";

/// The sentence a `done=` code adds to a page's notice after an import.
#[must_use]
pub(crate) fn done_text(code: &str) -> Option<String> {
    if let Some(n) = code.strip_prefix("skipped-")
        && let Ok(n) = n.parse::<usize>()
    {
        let what = if n == 1 {
            "1 entry inside the folder (a link, .git or a special file) wasn't".to_owned()
        } else {
            format!("{n} entries inside the folder (links, .git or special files) weren't")
        };
        return Some(format!(
            "{what} copied, so the original stays; delete it by hand once Mixtape's copy works."
        ));
    }
    Some(
        match code {
            "already" => {
                "Mixtape already has this skill. The next update links Mixtape's copy in its place."
            }
            "kept" => "It stays outside Mixtape and isn't offered again.",
            "imported" => "Imported into Mixtape.",
            "instruction-merged" => "Merged into Global AGENTS.md.",
            "hook" => "The next update swaps the hand-made entry for Mixtape's.",
            "hook-manual" => {
                "Imported into Mixtape. Remove the original file or entry after syncing so it doesn't run twice."
            }
            "hook-deleted" => "Removed from Mixtape; the next update takes it off your machines.",
            "subagent-deleted" => {
                "Removed from Mixtape; the next update takes its link off your machines."
            }
            "script" => {
                "Its script is in Mixtape now, so the next update carries it to your machines."
            }
            "machine" => "From the next update it runs on this machine only.",
            "notes" => {
                "Once every note there is in Mixtape, mxtp links Claude Code's folder to Mixtape's."
            }
            "theirs" => "Mixtape now holds this machine's copy.",
            "proposal" => "It's in Mixtape now, and reaches your machines with the next update.",
            "proposal-paused" => {
                "Approved and paused in Mixtape; enable it on Hooks whenever you're ready."
            }
            "declined" => "Declined. That machine won't offer it again unless it changes.",
            _ => return None,
        }
        .to_owned(),
    )
}

// ---------------------------------------------------------------- view models

/// One outside skill on the Skills page.
#[derive(Debug, Clone)]
pub struct SkillRow {
    pub key: String,
    pub name: String,
    pub source: String,
    /// The full path when `source` shortens it.
    pub source_title: String,
    pub flag: String,
    pub marks: Vec<AgentMark>,
    pub all: bool,
    /// `import`, `same` (Mixtape has it already), `differs` (Mixtape has another copy) or
    /// `blocked`.
    pub state: &'static str,
    /// The project it was found in, which it may go to instead of Global.
    pub project: Option<String>,
    pub compare: Option<String>,
    /// What a copy leaves out, as one line; mxtp won't replace such an original.
    pub left_out: String,
}

/// A skill on this machine that Mixtape lists and leaves where it is: built into Mixtape,
/// built into an agent, from a plugin or a tool, already in Mixtape (mxtp swaps it for
/// Mixtape's link), or broken.
#[derive(Debug, Clone)]
pub struct BuiltInRow {
    pub name: String,
    /// Short provenance badge or error flag, e.g. `"Installed by Mixtape"`, `"Installed by Omarchy"`,
    /// `"Installed by Codex"`, `"Plugin: superpowers"`, `"Already in Mixtape"`, or `"Broken link"`.
    pub flag: String,
    pub marks: Vec<AgentMark>,
    pub all: bool,
    /// Description or origin shown in the drawer.
    pub source: String,
    /// The full path when `source` shortens it.
    pub source_title: String,
    /// Optional quiet hint shown in the drawer.
    pub note: String,
    pub path: String,
    /// An outside item's key, which Leave it outside / Copy into Mixtape takes; populated for
    /// `blocked` errors and external `tool` skills (never Mixtape/agent built-ins or `same`).
    pub key: String,
    /// True for local `Origin::Tool` skills that have a valid `SKILL.md` and can be explicitly
    /// copied into Mixtape via passkey confirmation.
    pub can_copy: bool,
    /// `"mixtape"`, `"builtin"`, `"tool"`, `"same"`, or `"blocked"` (true errors only).
    pub state: &'static str,
}

/// One outside skill reported by a paired remote machine (`Report::outside`), shown on
/// `/skills#outside` with calm machine pills, status badges, and passkey-confirmed import
/// or machine-qualified Leave it outside.
#[derive(Debug, Clone)]
#[allow(clippy::struct_excessive_bools)]
pub struct RemoteSkillRow {
    pub machine: String,
    pub key: String,
    /// Machine-qualified key recorded in `[keep]` (`skill:<machine_lower>:<path>`).
    pub keep_key: String,
    pub name: String,
    pub path: String,
    pub target: String,
    pub description: String,
    pub marks: Vec<AgentMark>,
    pub all: bool,
    pub agents: Vec<&'static str>,
    /// Calm advisory tool label (`"Installed by Omarchy"`, `"Installed by a tool"`), empty for owner skills.
    pub tool_label: String,
    /// Raw formatted tool name (`"Omarchy"`, `"a tool"`), empty for owner skills.
    pub tool_owner: String,
    /// `"ready"`, `"pending"`, `"blocked"`, `"differs"`, `"same"`, or `"tool"`.
    pub state: &'static str,
    pub note: String,
    pub has_secret: bool,
    pub has_scripts: bool,
    pub has_flags: bool,
    /// Waiting `Kind::Skill` proposal id on the hub, when staged.
    pub proposal_id: String,
}

/// The Outside Mixtape and Agent & tool skills parts of the Skills page.
#[derive(Debug, Default)]
pub struct SkillsOutside {
    /// Shown only on the Global/All scopes: these are the login's own folders.
    pub show: bool,
    /// What the owner can bring in or compare ([`actionable`]).
    pub rows: Vec<SkillRow>,
    /// Outside skills reported by paired remote machines (`Report::outside`).
    pub remote: Vec<RemoteSkillRow>,
    pub built_in: Vec<BuiltInRow>,
    /// Active built-in Mixtape skills (`mixtape`, `dream`, and `mixtape-artifacts` when enabled)
    /// not overridden by a Global skill of the same name.
    pub mixtape_builtins: usize,
    /// Rows Bring all in would copy (local plain + ready non-tool, non-script remote proposals).
    pub importable: usize,
    /// Ready non-tool, non-flagged, non-script remote skill proposals eligible for Import all.
    /// When `> 0`, the Import all button requires passkey confirmation (`import_all_skills`).
    pub remote_importable: usize,
    pub kept: usize,
    /// Tidy up's offer ([`crate::tidy::offer`]); the link shows when there is one.
    pub tidy: Option<String>,
}

/// Whether an outside skill is one the owner can act on ([`OutsideSkill::actionable`]):
/// Home, the Skills page's section and Tidy up offer, the Tidy page.
#[must_use]
pub(crate) fn actionable(item: &OutsideSkill) -> bool {
    item.actionable()
}

/// Where an outside skill comes from, in words, and the full path when the words shorten
/// it (for a `title`): a path outside the home shows only its folder's name.
fn skill_source(item: &OutsideSkill) -> (String, String) {
    let (words, path) = match &item.origin {
        Origin::OwnFolder => ("Its own folder in", parent_of(&item.entries[0])),
        Origin::Linked { target } | Origin::Tool { target, .. } => ("Linked from", target.as_str()),
        Origin::Broken { target } => ("Broken link to", target.as_str()),
    };
    let (shown, full) = shown_path(path);
    (format!("{words} {shown}"), full)
}

/// A path as a row shows it: `~/…` as it is; anything else by its last part, with the
/// whole path returned second for a `title`.
#[must_use]
pub(crate) fn shown_path(path: &str) -> (String, String) {
    if !path.starts_with('/') {
        return (path.to_owned(), String::new());
    }
    let last = path
        .trim_end_matches('/')
        .rsplit('/')
        .next()
        .unwrap_or(path);
    (format!("…/{last}"), path.to_owned())
}

fn parent_of(shown: &str) -> &str {
    shown.rsplit_once('/').map_or(shown, |(p, _)| p)
}

fn skill_row(snap: &Snapshot, item: &OutsideSkill) -> SkillRow {
    let (marks, all) = views::agent_marks(snap, &item.kinds);
    let (state, flag) = match (&item.clash, item.blocked()) {
        (_, Some(reason)) => ("blocked", reason),
        (Some(c), None) if c.same => ("same", "Already in Mixtape".to_owned()),
        (Some(_), None) => ("differs", "Mixtape has another copy".to_owned()),
        (None, None) => ("import", String::new()),
    };
    let (source, source_title) = skill_source(item);
    SkillRow {
        key: item.key.clone(),
        name: item.name.clone(),
        source,
        source_title,
        flag,
        marks,
        all,
        state,
        project: item.project.as_ref().map(ToString::to_string),
        compare: (state == "differs").then(|| format!("/import/compare?key={}", query(&item.key))),
        left_out: item.left_out.join(", "),
    }
}

/// Percent-encodes a query value.
pub(crate) fn query(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' | b'/' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

/// Whether a skill row is for Bring all in: importable, not left outside, no clash.
pub(crate) fn plain_import(item: &OutsideSkill) -> bool {
    !item.kept && item.blocked().is_none() && item.clash.is_none()
}

/// Built-in skills shipped by `mxtp` unless overridden by a Global skill of the same name.
/// Tuple: `(name, description, requires_artifacts_enabled)`.
const MIXTAPE_BUILTINS: [(&str, &str, bool); 3] = [
    (
        "mixtape",
        "Manage skills, instructions, memory, hooks, and MCP servers on your Mixtape hub.",
        false,
    ),
    (
        "dream",
        "Consolidate memories and harvest corrections across agent sessions.",
        false,
    ),
    (
        "mixtape-artifacts",
        "Publish HTML pages, reports, diagrams, and small static sites to your Mixtape hub as Artifacts.",
        true,
    ),
];

fn matches_any(q: &str, fields: &[&str]) -> bool {
    q.is_empty() || fields.iter().any(|f| f.to_lowercase().contains(q))
}

fn built_in_outside_row(snap: &Snapshot, s: &OutsideSkill) -> BuiltInRow {
    let (marks, all) = views::agent_marks(snap, &s.kinds);
    let (source, source_title) = skill_source(s);
    let (state, flag, key, can_copy, note) = if let Some(label) = s.tool_label() {
        let can_copy = s.can_copy_tool();
        let note = if can_copy {
            "Managed by an external tool. Copy into Mixtape creates your own editable copy synced across your machines."
                .to_owned()
        } else {
            String::new()
        };
        ("tool", label, s.key.clone(), can_copy, note)
    } else if let Some(reason) = s.blocked() {
        ("blocked", reason, s.key.clone(), false, String::new())
    } else {
        (
            "same",
            "Already in Mixtape".to_owned(),
            String::new(),
            false,
            "Mixtape has the same skill; the next update swaps in Mixtape's copy on each machine."
                .to_owned(),
        )
    };
    BuiltInRow {
        name: s.name.clone(),
        flag,
        marks,
        all,
        source,
        source_title,
        note,
        path: s.entries.join(", "),
        key,
        can_copy,
        state,
    }
}

#[must_use]
pub(crate) fn skills_outside(
    snap: &Snapshot,
    scope: &views::ViewScope,
    q: &str,
    attention: bool,
    artifacts_active: bool,
) -> SkillsOutside {
    let o = &snap.outside;
    let q = q.trim().to_lowercase();
    let show = matches!(scope, views::ViewScope::Global | views::ViewScope::All);
    let active_mixtape: Vec<(&str, &str)> = MIXTAPE_BUILTINS
        .iter()
        .filter(|(_, _, needs_artifacts)| !needs_artifacts || artifacts_active)
        .filter(|(name, _, _)| {
            !snap
                .catalog
                .skills
                .iter()
                .any(|s| s.home.scope() == Scope::Global && s.name.as_str() == *name)
        })
        .map(|(name, desc, _)| (*name, *desc))
        .collect();
    let mixtape_builtins = active_mixtape.len();

    let built_in = if attention {
        Vec::new()
    } else {
        active_mixtape
            .into_iter()
            .map(|(name, desc)| {
                let (marks, all) = views::skill_agent_marks(snap, name);
                BuiltInRow {
                    name: name.to_owned(),
                    flag: "Installed by Mixtape".to_owned(),
                    marks,
                    all,
                    source: desc.to_owned(),
                    source_title: String::new(),
                    note: "Shipped by mxtp; add a Global skill with the same name to override it."
                        .to_owned(),
                    path: format!("~/.local/share/mixtape/builtin-skills/{name}/SKILL.md"),
                    key: String::new(),
                    can_copy: false,
                    state: "mixtape",
                }
            })
            .chain(o.built_in.iter().map(|b| BuiltInRow {
                marks: vec![AgentMark {
                    icon: crate::assets::agent_mark(b.agent),
                    label: views::short(b.agent).to_owned(),
                }],
                all: false,
                flag: b.provenance_label(),
                name: b.name.clone(),
                source: b.source.clone(),
                source_title: String::new(),
                note: String::new(),
                path: b.path.clone(),
                key: String::new(),
                can_copy: false,
                state: "builtin",
            }))
            .chain(
                o.skills
                    .iter()
                    .filter(|s| !s.kept && !actionable(s))
                    .map(|s| built_in_outside_row(snap, s)),
            )
            .filter(|r| matches_any(&q, &[&r.name, &r.source, &r.flag]))
            .collect()
    };

    SkillsOutside {
        show,
        rows: o
            .skills
            .iter()
            .filter(|s| actionable(s) && matches_any(&q, &[&s.name]))
            .map(|s| skill_row(snap, s))
            .collect(),
        remote: Vec::new(),
        built_in,
        mixtape_builtins,
        importable: o.skills.iter().filter(|s| plain_import(s)).count(),
        remote_importable: 0,
        kept: o.skills.iter().filter(|s| s.kept).count(),
        tidy: crate::tidy::offer(snap),
    }
}

/// Collects remote outside skills reported by paired machines other than the hub, matched
/// against waiting/approved `Kind::Skill` proposals and machine-qualified `[keep]` entries
/// (`skill:<machine_lower>:<path>`). Returns `(rows, kept_count)`.
///
/// Hard-blocked, secret-bearing, and flagged entries are evaluated BEFORE prior-approval
/// suppression so a newly broken/leaky copy on a machine is never silently hidden.
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_skill_rows(s: &AppState, snap: &Snapshot) -> (Vec<RemoteSkillRow>, usize) {
    use mixtape_core::catalog::{Keep, KeepKind};
    use mixtape_core::proposal::{Kind as ProposalKind, State as ProposalStage};

    let Some(w) = &s.writer else {
        return (Vec::new(), 0);
    };
    let keep = &snap.catalog.placements.keep;
    let clients = w.clients.list();
    let waiting = crate::proposal_review::waiting_skills(s);
    let global_skills: std::collections::BTreeMap<&str, &mixtape_core::catalog::Skill> = snap
        .catalog
        .skills
        .iter()
        .filter(|sk| sk.home.scope() == Scope::Global)
        .map(|sk| (sk.name.as_str(), sk))
        .collect();
    let mut rows = Vec::new();
    let mut kept_count = 0usize;
    let mut seen: BTreeSet<(String, String)> = BTreeSet::new();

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
            .filter(|st| st.kind == ProposalKind::Skill && st.state == ProposalStage::Approved)
            .map(|st| st.name)
            .collect();
        let machine_lower = client.machine.to_ascii_lowercase();
        for skill in &report.outside {
            let keep_key = Keep::remote_key(KeepKind::Skill, &client.machine, &skill.path);
            if keep.items.contains(&keep_key) {
                kept_count += 1;
                continue;
            }
            if !seen.insert((machine_lower.clone(), skill.path.clone())) {
                continue;
            }
            let matched_proposal = waiting
                .iter()
                .find(|p| p.client_id == client.id && p.proposal.found == skill.path)
                .or_else(|| {
                    waiting.iter().find(|p| {
                        p.client_id == client.id
                            && p.proposal.found.is_empty()
                            && p.proposal.name == skill.name
                    })
                });
            let existing = global_skills.get(skill.name.as_str()).copied();
            let same_digest = existing.is_some_and(|sk| {
                skill.digest.as_deref().is_some_and(|remote_d| {
                    outside::skill_folder(&s.sources, &sk.home, sk.name.as_str())
                        .and_then(|dir| library::read_tree(&dir).ok())
                        .and_then(|t| t.exact_digest())
                        .as_deref()
                        == Some(remote_d)
                })
            });
            let tool_owner = skill
                .tool_owner
                .as_deref()
                .map(outside::format_tool_name)
                .filter(|t| !t.is_empty())
                .unwrap_or_default();
            let tool_label = if tool_owner.is_empty() {
                String::new()
            } else {
                format!("Installed by {tool_owner}")
            };

            // 1. Hard blocks and secrets ALWAYS surface first (never suppressed by prior approvals).
            let (state, note, proposal_id) = if skill.has_secret || skill.blocked.is_some() {
                let msg = skill.blocked.clone().unwrap_or_else(|| {
                    "Holds what looks like a secret; secrets never go in git. Remove the secret first"
                        .to_owned()
                });
                (
                    "blocked",
                    format!("{msg}.").replace("..", "."),
                    String::new(),
                )
            } else if !tool_owner.is_empty() {
                // 2. Calm advisory tool provenance (never red).
                if let Some(prop) = matched_proposal {
                    if existing.is_some() {
                        (
                            "differs",
                            format!(
                                "Mixtape already has a skill named {}. Review the staged copy from {} above.",
                                skill.name, client.machine
                            ),
                            prop.id.clone(),
                        )
                    } else {
                        (
                            "tool",
                            format!(
                                "Staged from {} for opt-in copy. Copy into Mixtape creates your own editable copy synced across your machines.",
                                client.machine
                            ),
                            prop.id.clone(),
                        )
                    }
                } else if existing.is_some()
                    && !skill.has_flags
                    && (same_digest || approved_names.contains(&skill.name))
                {
                    continue;
                } else {
                    (
                        "tool",
                        format!(
                            "Managed by {tool_owner} on {}. Stays outside Mixtape by default; stage it from that machine if you want your own copy in Mixtape.",
                            client.machine
                        ),
                        String::new(),
                    )
                }
            } else if let Some(prop) = matched_proposal {
                // 3. Staged proposal ready for review/import.
                if same_digest {
                    continue;
                }
                if existing.is_some() {
                    (
                        "differs",
                        format!(
                            "Mixtape has another copy of {}. Review the staged proposal from {} above.",
                            skill.name, client.machine
                        ),
                        prop.id.clone(),
                    )
                } else if skill.has_flags {
                    (
                        "ready",
                        format!(
                            "Staged from {} (flagged by content scanner). Review before importing.",
                            client.machine
                        ),
                        prop.id.clone(),
                    )
                } else {
                    (
                        "ready",
                        format!(
                            "Staged from {}. Import copies it into Mixtape and syncs it to your machines.",
                            client.machine
                        ),
                        prop.id.clone(),
                    )
                }
            } else if skill.has_flags {
                // 4. Content scanner flagged on machine (never suppressed by prior approvals).
                (
                    "blocked",
                    format!(
                        "Flagged by the content scanner on {}, so it wasn't uploaded automatically.",
                        client.machine
                    ),
                    String::new(),
                )
            } else if existing.is_some() {
                // 5. Already in Mixtape (or just approved on a previous check-in).
                if same_digest || approved_names.contains(&skill.name) {
                    continue;
                }
                (
                    "differs",
                    format!(
                        "Mixtape already has a skill named {} with different files.",
                        skill.name
                    ),
                    String::new(),
                )
            } else {
                // 6. Discovered, waiting for next check-in or manual stage.
                (
                    "pending",
                    format!(
                        "Waiting for {} to upload this skill on its next check-in.",
                        client.machine
                    ),
                    String::new(),
                )
            };

            let (marks, all) = views::agent_marks(snap, &skill.agents);
            let agents: Vec<&'static str> = skill.agents.iter().map(|k| k.id()).collect();
            let key = if skill.key.is_empty() {
                Keep::key(KeepKind::Skill, &skill.path)
            } else {
                skill.key.clone()
            };
            rows.push(RemoteSkillRow {
                machine: client.machine.clone(),
                key,
                keep_key,
                name: skill.name.clone(),
                path: skill.path.clone(),
                target: skill.target.clone().unwrap_or_default(),
                description: skill.description.clone(),
                marks,
                all,
                agents,
                tool_label,
                tool_owner,
                state,
                note,
                has_secret: skill.has_secret,
                has_scripts: skill.has_scripts,
                has_flags: skill.has_flags,
                proposal_id,
            });
        }
    }
    rows.sort_by(|a, b| {
        (
            a.machine.to_ascii_lowercase(),
            a.name.as_str(),
            a.path.as_str(),
        )
            .cmp(&(
                b.machine.to_ascii_lowercase(),
                b.name.as_str(),
                b.path.as_str(),
            ))
    });
    (rows, kept_count)
}

/// Full Outside Mixtape view for `/skills`, combining hub-local outside skills,
/// Agent & tool skills (`#built-in`), and remote paired machines' reported outside skills.
#[must_use]
pub(crate) fn skills_outside_page(
    s: &AppState,
    snap: &Snapshot,
    scope: &views::ViewScope,
    q: &str,
    attention: bool,
    artifacts_active: bool,
) -> SkillsOutside {
    let mut out = skills_outside(snap, scope, q, attention, artifacts_active);
    if !out.show {
        return out;
    }
    let q_lower = q.trim().to_lowercase();
    let (all_remote, kept_remote) = remote_skill_rows(s, snap);
    let remote_importable = all_remote
        .iter()
        .filter(|r| {
            r.state == "ready"
                && !r.proposal_id.is_empty()
                && r.tool_owner.is_empty()
                && !r.has_flags
                && !r.has_secret
                && !r.has_scripts
        })
        .count();
    let remote: Vec<RemoteSkillRow> = all_remote
        .into_iter()
        .filter(|r| !attention || matches!(r.state, "blocked" | "differs" | "ready"))
        .filter(|r| {
            matches_any(
                &q_lower,
                &[
                    &r.name,
                    &r.machine,
                    &r.path,
                    &r.description,
                    &r.tool_label,
                    r.state,
                ],
            )
        })
        .collect();
    out.importable += remote_importable;
    out.remote_importable = remote_importable;
    out.kept += kept_remote;
    out.remote = remote;
    out
}

/// One of Claude Code's notes on the Memory page.
#[derive(Debug, Clone)]
pub struct NoteRow {
    pub key: String,
    pub file: String,
    /// `new`, `same` or `differs`.
    pub state: &'static str,
    pub label: &'static str,
}

#[derive(Debug, Clone)]
pub struct NotesGroup {
    pub project: String,
    pub folder: String,
    pub rows: Vec<NoteRow>,
    pub new: usize,
    pub problem: Option<String>,
}

#[derive(Debug, Clone)]
pub struct StrayNoteRow {
    pub key: String,
    pub file: String,
    pub slug: String,
    /// `new`, `same`, `differs`, or `blocked`.
    pub state: &'static str,
    pub label: String,
    pub blocked: String,
}

#[derive(Debug, Clone)]
pub struct StrayGroup {
    pub name: String,
    pub key: String,
    pub folder: String,
    pub rows: Vec<StrayNoteRow>,
    pub new: usize,
}

#[derive(Debug, Clone)]
pub struct RemoteMemoryRow {
    pub machine: String,
    pub key: String,
    /// Machine-qualified key recorded in `[keep]` (`memory:<machine_lower>:<shown>`).
    pub keep_key: String,
    pub file: String,
    pub shown: String,
    pub scope_label: String,
    pub project: String,
    /// `new`, `same`, `differs`, `pending`, or `blocked`.
    pub state: &'static str,
    pub note: String,
    pub has_secret: bool,
    /// Waiting `Kind::Note` proposal id on the hub, when staged.
    pub proposal_id: String,
}

/// The Outside Mixtape part of the Memory page.
#[derive(Debug, Default)]
pub struct MemoryOutside {
    pub groups: Vec<NotesGroup>,
    /// Unregistered Claude Code project memory folders on the hub (importable into Global).
    pub stray: Vec<StrayGroup>,
    /// Outside memory notes reported by paired remote machines (`Report::memory_outside`).
    pub remote: Vec<RemoteMemoryRow>,
    /// Total clean importable notes across local project notes, local stray notes, and
    /// staged non-replacing remote note proposals.
    pub importable: usize,
    /// Total outside notes left outside by choice (local + remote).
    pub kept: usize,
    /// The project a project-scoped page shows, for Import all.
    pub project: String,
}

/// Extracts a clean, human-readable project label from a mangled Claude Code project folder
/// name (such as `-home-owner-Projects-alpha`) or a full path containing `.claude/projects/`.
#[must_use]
pub(crate) fn claude_project_label(raw: &str, home: &std::path::Path) -> String {
    outside::claude_project_label(raw, home)
}

/// A readable name for one of Claude Code's per-repo folders.
#[must_use]
pub(crate) fn stray_name(key: &str, home: &std::path::Path) -> String {
    outside::claude_project_label(key, home)
}

#[must_use]
pub(crate) fn memory_outside(
    snap: &Snapshot,
    scope: &Scope,
    home: &std::path::Path,
    pending: &crate::proposal_review::PendingNotes,
) -> MemoryOutside {
    let mut kept_local = 0usize;
    let groups: Vec<NotesGroup> = snap
        .outside
        .memory
        .iter()
        .filter(|p| scope.project().is_none_or(|s| s == &p.project))
        .filter_map(|p| {
            kept_local += p.notes.iter().filter(|n| n.kept).count();
            let rows: Vec<NoteRow> = p
                .notes
                .iter()
                .filter(|n| !n.kept && !pending.contains(p.project.as_str(), &n.file, &p.shown))
                .map(|n| {
                    let (state, label) = match n.state {
                        NoteState::New => ("new", ""),
                        NoteState::Same => ("same", "In Mixtape"),
                        NoteState::Differs => ("differs", "Mixtape's copy differs"),
                    };
                    NoteRow {
                        key: n.key.clone(),
                        file: n.file.clone(),
                        state,
                        label,
                    }
                })
                .collect();
            if rows.is_empty() && p.problem.is_none() {
                return None;
            }
            Some(NotesGroup {
                project: p.project.to_string(),
                folder: p.shown.clone(),
                new: rows.iter().filter(|r| r.state == "new").count(),
                rows,
                problem: p.problem.clone(),
            })
        })
        .collect();
    let stray: Vec<StrayGroup> = if scope == &Scope::Global {
        snap.outside
            .stray_memory
            .iter()
            .filter_map(|s| {
                kept_local += s.items.iter().filter(|n| n.kept).count();
                let rows: Vec<StrayNoteRow> = s
                    .items
                    .iter()
                    .filter(|n| !n.kept && !pending.contains("", &n.file, &s.shown))
                    .map(|n| {
                        let (state, label, blocked) = if let Some(why) = &n.blocked {
                            ("blocked", String::new(), why.clone())
                        } else {
                            match n.state {
                                NoteState::New => ("new", String::new(), String::new()),
                                NoteState::Same => ("same", "In Mixtape".to_owned(), String::new()),
                                NoteState::Differs => (
                                    "differs",
                                    "Mixtape's copy differs".to_owned(),
                                    String::new(),
                                ),
                            }
                        };
                        StrayNoteRow {
                            key: n.key.clone(),
                            file: n.file.clone(),
                            slug: n.slug.to_string(),
                            state,
                            label,
                            blocked,
                        }
                    })
                    .collect();
                if rows.is_empty() {
                    return None;
                }
                let new = rows.iter().filter(|r| r.state == "new").count();
                Some(StrayGroup {
                    name: stray_name(&s.key, home),
                    key: s.key.clone(),
                    folder: s.shown.clone(),
                    rows,
                    new,
                })
            })
            .collect()
    } else {
        Vec::new()
    };
    let project_new: usize = groups.iter().map(|g| g.new).sum();
    let stray_new: usize = stray.iter().map(|g| g.new).sum();
    MemoryOutside {
        importable: project_new + stray_new,
        kept: kept_local,
        groups,
        stray,
        remote: Vec::new(),
        project: scope
            .project()
            .map_or_else(String::new, ToString::to_string),
    }
}

/// Collects remote outside memory notes reported by paired machines other than the hub,
/// matched against waiting/approved `Kind::Note` proposals and machine-qualified `[keep]`
/// entries (`memory:<machine_lower>:<shown>`). Returns `(rows, kept_count)`.
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_memory_rows(
    s: &AppState,
    scope: &Scope,
    keep: &mixtape_core::catalog::Keep,
) -> (Vec<RemoteMemoryRow>, usize) {
    use mixtape_core::catalog::{Keep, KeepKind};
    use mixtape_core::proposal::{Kind as ProposalKind, State as ProposalStage};

    let Some(w) = &s.writer else {
        return (Vec::new(), 0);
    };
    let clients = w.clients.list();
    let waiting = crate::proposal_review::waiting_notes(s);
    let mut rows = Vec::new();
    let mut kept_count = 0usize;
    let mut seen: BTreeSet<(String, String)> = BTreeSet::new();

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
            .filter(|st| st.kind == ProposalKind::Note && st.state == ProposalStage::Approved)
            .map(|st| st.name)
            .collect();
        let machine_lower = client.machine.to_ascii_lowercase();
        for note in &report.memory_outside {
            if let Some(filter_proj) = scope.project()
                && note.project.as_ref() != Some(filter_proj)
            {
                continue;
            }
            let keep_key = Keep::remote_key(KeepKind::Memory, &client.machine, &note.shown);
            if keep.items.contains(&keep_key) {
                kept_count += 1;
                continue;
            }
            if !seen.insert((machine_lower.clone(), note.shown.clone())) {
                continue;
            }
            let matched_proposal = waiting
                .iter()
                .find(|p| p.client_id == client.id && p.proposal.found == note.shown)
                .or_else(|| {
                    waiting.iter().find(|p| {
                        p.client_id == client.id
                            && p.proposal.project == note.project
                            && p.proposal
                                .files
                                .first()
                                .is_some_and(|f| f.path == note.file)
                    })
                });
            let (dest_rel, expected_name) = if let Some(proj) = &note.project {
                (
                    format!("memory/projects/{proj}/{}", note.file),
                    note.file
                        .strip_suffix(".md")
                        .unwrap_or(&note.file)
                        .to_owned(),
                )
            } else {
                let slug = outside::stray_note_slug(&note.folder_key, &note.file, &s.sources.home);
                (format!("memory/{slug}.md"), slug.to_string())
            };
            let store_bytes = std::fs::symlink_metadata(s.sources.knowledge.join(&dest_rel))
                .ok()
                .filter(std::fs::Metadata::is_file)
                .and_then(|_| {
                    mixtape_fs::safe_path::read_bounded_regular(
                        &s.sources.knowledge.join(&dest_rel),
                        1024 * 1024,
                    )
                    .ok()
                });
            if store_bytes.is_some()
                && matched_proposal.is_none()
                && approved_names.contains(&expected_name)
            {
                continue;
            }
            let (state, note_msg, proposal_id) = if note.has_secret || note.blocked.is_some() {
                let msg = note.blocked.clone().unwrap_or_else(|| {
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
                    .map(|(_, b, _)| b);
                if let (Some(ours), Some(theirs)) = (store_bytes.as_deref(), incoming.as_deref()) {
                    if ours == theirs {
                        continue;
                    }
                    (
                        "differs",
                        format!(
                            "Mixtape has another copy at {dest_rel}. Review the proposal from {} above.",
                            client.machine
                        ),
                        prop.id.clone(),
                    )
                } else {
                    (
                        "new",
                        format!(
                            "Staged from {}. Import copies it into {dest_rel} and syncs it to your machines.",
                            client.machine
                        ),
                        prop.id.clone(),
                    )
                }
            } else if store_bytes.is_some() {
                (
                    "same",
                    format!("Mixtape already has a note at {dest_rel}."),
                    String::new(),
                )
            } else {
                (
                    "pending",
                    format!(
                        "Waiting for {} to stage this note on its next check-in.",
                        client.machine
                    ),
                    String::new(),
                )
            };
            let scope_label = match &note.project {
                Some(p) => p.to_string(),
                None if !note.folder_key.is_empty() => format!(
                    "{} → Global",
                    claude_project_label(&note.folder_key, &s.sources.home)
                ),
                None => "Global".to_owned(),
            };
            rows.push(RemoteMemoryRow {
                machine: client.machine.clone(),
                key: note.key.clone(),
                keep_key,
                file: note.file.clone(),
                shown: note.shown.clone(),
                scope_label,
                project: note
                    .project
                    .as_ref()
                    .map_or_else(String::new, ToString::to_string),
                state,
                note: note_msg,
                has_secret: note.has_secret,
                proposal_id,
            });
        }
    }
    rows.sort_by(|a, b| {
        (
            a.machine.to_ascii_lowercase(),
            a.project.as_str(),
            a.file.as_str(),
            a.shown.as_str(),
        )
            .cmp(&(
                b.machine.to_ascii_lowercase(),
                b.project.as_str(),
                b.file.as_str(),
                b.shown.as_str(),
            ))
    });
    (rows, kept_count)
}

/// Full Outside Mixtape view for `/memory`, combining hub-local project notes, hub-local
/// stray notes, and remote paired machines' reported outside notes.
#[must_use]
pub(crate) fn memory_outside_page(
    s: &AppState,
    snap: &Snapshot,
    scope: &Scope,
    pending: &crate::proposal_review::PendingNotes,
) -> MemoryOutside {
    let mut out = memory_outside(snap, scope, &s.sources.home, pending);
    let (remote, kept_remote) = remote_memory_rows(s, scope, &snap.catalog.placements.keep);
    let remote_importable = remote
        .iter()
        .filter(|r| r.state == "new" && !r.proposal_id.is_empty())
        .count();
    out.importable += remote_importable;
    out.kept += kept_remote;
    out.remote = remote;
    out
}

/// One hook found in a harness's config, on the Hooks page.
#[derive(Debug, Clone)]
pub struct HookRow {
    pub key: String,
    pub icon: &'static str,
    pub harness: &'static str,
    /// Secrets masked.
    pub command: String,
    pub event: String,
    pub config: String,
    pub timeout: String,
    /// Calm provenance pill (e.g. `"Added by omarchy"` or `"Added by a tool"`), empty for owner hooks.
    pub tool_owner: String,
    /// Hard block reason (secrets, unsupported event/harness, project hook); empty when importable.
    pub flag: String,
    pub name: String,
    pub importable: bool,
    /// True when importing this hook requires explicit `allow_tool=1` opt-in (tool-owned, no hard block).
    pub allow_tool: bool,
    /// The script it runs, which Bring in copies into its folder.
    pub carries: String,
    /// Why it would run on this machine only, when it would.
    pub machine_only: String,
    /// Registered project slug when found in a project repo's config; empty for global configs.
    pub project: String,
    /// One-line manual cleanup guidance when Mixtape doesn't remove the original on sync.
    pub cleanup_notice: String,
}

#[derive(Debug, Default)]
pub struct HooksOutside {
    pub rows: Vec<HookRow>,
    pub importable: usize,
}

/// Hard reason a hook can't come in even with explicit owner opt-in: [`OutsideHook::hard_blocked`]
/// (secret, unsupported event/harness, project hook), or it can run on this machine only and
/// `machine` (this machine's paired name) is unknown.
pub(crate) fn hook_hard_blocked(
    h: &OutsideHook,
    machine: &Result<String, String>,
) -> Option<String> {
    h.hard_blocked().or_else(|| {
        h.carry
            .machine_only
            .as_ref()
            .and(machine.as_ref().err())
            .cloned()
    })
}

/// Why a hook can't come in automatically: [`OutsideHook::blocked`] (which includes advisory
/// tool ownership and secrets), or it can run on this machine only and `machine` is unknown.
pub(crate) fn hook_blocked(h: &OutsideHook, machine: &Result<String, String>) -> Option<String> {
    h.blocked().or_else(|| {
        h.carry
            .machine_only
            .as_ref()
            .and(machine.as_ref().err())
            .cloned()
    })
}

/// Whether an outside hook is shown in `/hooks`'s "Outside Mixtape" list and counted on
/// Home's `Hooks` tile.
#[must_use]
pub(crate) const fn is_visible_outside_hook(h: &OutsideHook) -> bool {
    !h.kept
}

/// How many outside hooks are visible on this machine — the single source of truth shared
/// by Home's `Hooks` tile and `/hooks`.
#[must_use]
pub(crate) fn outside_hooks_count(snap: &Snapshot) -> usize {
    snap.outside
        .hooks
        .iter()
        .filter(|h| is_visible_outside_hook(h))
        .count()
}

#[must_use]
pub(crate) fn hooks_outside(snap: &Snapshot, machine: &Result<String, String>) -> HooksOutside {
    let rows: Vec<HookRow> = snap
        .outside
        .hooks
        .iter()
        .filter(|h| is_visible_outside_hook(h))
        .map(|h| {
            let tool_owner = h.tool_owner().map_or_default(|t| format!("Added by {t}"));
            let hard = hook_hard_blocked(h, machine);
            let importable = hard.is_none();
            let allow_tool = !tool_owner.is_empty() && importable;
            HookRow {
                key: h.key.clone(),
                icon: crate::assets::agent_mark(h.kind),
                harness: views::short(h.kind),
                command: views::mask_secrets(&h.command),
                event: format!(
                    "{} · {}",
                    h.event,
                    h.matcher.as_deref().unwrap_or("every tool")
                ),
                config: h.config.clone(),
                timeout: h.timeout.map_or_else(String::new, |t| format!("{t}s")),
                tool_owner,
                importable,
                allow_tool,
                flag: hard.unwrap_or_default(),
                name: h.name.clone(),
                carries: h
                    .carry
                    .file
                    .as_ref()
                    .and(h.carry.script.clone())
                    .unwrap_or_default(),
                machine_only: h.carry.machine_only.clone().unwrap_or_default(),
                project: h.project().unwrap_or_default().to_owned(),
                cleanup_notice: h.cleanup_notice().unwrap_or_default(),
            }
        })
        .collect();
    HooksOutside {
        importable: rows
            .iter()
            .filter(|r| r.importable && !r.allow_tool)
            .count(),
        rows,
    }
}

/// How many outside skills the owner can act on ([`actionable`]).
#[must_use]
pub(crate) fn outside_count(snap: &Snapshot) -> usize {
    snap.outside.skills.iter().filter(|s| actionable(s)).count()
}

// ---------------------------------------------------------------- writing

/// One thing a change writes inside a repo.
pub(crate) enum Write {
    /// A new folder from a tree; `replace` removes what is there first.
    Tree {
        rel: String,
        tree: Tree,
        replace: bool,
    },
    File {
        rel: String,
        bytes: Vec<u8>,
    },
    /// A file whose execute bit is set as given (an edit of a hook's script keeps it).
    FileMode {
        rel: String,
        bytes: Vec<u8>,
        executable: bool,
    },
    Remove {
        rel: String,
    },
    /// A deletion the owner asked for (a hook, a copy Tidy up drops): like `Remove`, but
    /// refused when the folder holds anything git ignores, which no commit could bring back.
    Delete {
        rel: String,
    },
    /// Merges `text` into Global `AGENTS.md` under the git lock via `append_section`
    /// (never overwriting existing Global text; enforces 1 MB cap and secret check).
    AppendInstruction {
        source_label: String,
        text: String,
    },
    /// An edit of `mixtape/placements.toml`, read and written under the change's lock.
    Placements(PlacementsEdit),
}

pub(crate) type PlacementsEdit = Box<dyn Fn(&mut mixtape_core::catalog::Placements) + Send>;

impl Write {
    pub(crate) fn rel(&self) -> &str {
        match self {
            Self::Tree { rel, .. }
            | Self::File { rel, .. }
            | Self::FileMode { rel, .. }
            | Self::Remove { rel }
            | Self::Delete { rel } => rel,
            Self::AppendInstruction { .. } => "AGENTS.md",
            Self::Placements(_) => mixtape_core::catalog::PLACEMENTS_FILE,
        }
    }

    fn run(&self, root: &Path) -> Result<(), String> {
        let fail = |e: library::LibraryError| format!("{e}.");
        match self {
            Self::Tree { rel, tree, replace } => {
                if *replace {
                    library::remove_tree(root, rel).map_err(fail)?;
                }
                library::write_tree(root, rel, tree).map_err(fail)
            }
            Self::File { rel, bytes } => library::write_file(root, rel, bytes).map_err(fail),
            Self::FileMode {
                rel,
                bytes,
                executable,
            } => library::write_file_mode(root, rel, bytes, *executable).map_err(fail),
            Self::Remove { rel } => library::remove_tree(root, rel).map_err(fail),
            Self::Delete { rel } => {
                let repo = mixtape_git::Repo::open(root).map_err(|e| format!("{e}."))?;
                if repo
                    .has_ignored(Path::new(rel))
                    .map_err(|e| format!("{e}."))?
                {
                    return Err(format!(
                        "{rel} holds files git doesn't keep, so Mixtape couldn't undo deleting it; delete it by hand."
                    ));
                }
                library::remove_tree(root, rel).map_err(fail)
            }
            Self::AppendInstruction { source_label, text } => {
                if let Some(line) = mixtape_core::catalog::secret::secret_line(text) {
                    return Err(format!(
                        "{source_label} line {line} looks like a secret; secrets never go in git."
                    ));
                }
                let global_path = root.join("AGENTS.md");
                let current =
                    match mixtape_fs::safe_path::check_no_symlinks_along(root, &global_path, false)
                    {
                        Ok(true) => {
                            let raw = mixtape_fs::safe_path::read_bounded_regular(
                                &global_path,
                                mixtape_fs::outside_instructions::MAX_BYTES,
                            )
                            .map_err(|e| format!("Global AGENTS.md can't be read: {e}."))?;
                            String::from_utf8(raw)
                                .map_err(|_| "Global AGENTS.md isn't valid UTF-8.".to_owned())?
                        }
                        Ok(false) => String::new(),
                        Err(e) => return Err(format!("Global AGENTS.md can't be used: {e}.")),
                    };
                let joined =
                    mixtape_harness::instructions::append_section(&current, source_label, text);
                if joined.len() as u64 > mixtape_fs::outside_instructions::MAX_BYTES {
                    return Err("Global AGENTS.md would be larger than 1 MB.".to_owned());
                }
                if joined == current {
                    return Ok(());
                }
                library::write_file(root, "AGENTS.md", joined.as_bytes()).map_err(fail)
            }
            Self::Placements(edit) => crate::change::rewrite_placements(root, |p| {
                edit(p);
                Ok(())
            }),
        }
    }
}

/// One repo's writes and its commit message.
pub(crate) struct Plan {
    pub kind: RepoKind,
    pub root: PathBuf,
    pub writes: Vec<Write>,
    pub message: String,
}

/// The repo changes and the writer for a list of plans, in order.
pub(crate) fn to_change(plans: Vec<Plan>) -> (Vec<RepoChange>, Apply) {
    let repos = plans
        .iter()
        .map(|p| {
            let mut paths: Vec<PathBuf> = Vec::new();
            for w in &p.writes {
                let rel = PathBuf::from(w.rel());
                if !paths.contains(&rel) {
                    paths.push(rel);
                }
            }
            RepoChange {
                kind: p.kind.clone(),
                root: p.root.clone(),
                paths,
                message: p.message.clone(),
            }
        })
        .collect();
    let apply: Apply = Box::new(move || {
        for p in &plans {
            for w in &p.writes {
                w.run(&p.root)?;
            }
        }
        Ok(())
    });
    (repos, apply)
}

pub(crate) fn knowledge(s: &AppState, writes: Vec<Write>, message: String) -> Plan {
    Plan {
        kind: RepoKind::Knowledge,
        root: s.sources.knowledge.clone(),
        writes,
        message,
    }
}

/// Reads an outside skill's real folder, refusing secrets and honoring `allow_tool`.
pub(crate) fn read_source_with(
    s: &AppState,
    item: &OutsideSkill,
    allow_tool: bool,
) -> Result<Tree, String> {
    let tree = outside::read_skill_tree_safe(&s.sources.home, item, allow_tool)?;
    let insp = outside::inspect_skill_tree(&tree);
    if insp.has_secret {
        return Err(insp.secret_detail.unwrap_or_else(|| {
            "Holds what looks like a secret; secrets never go in git. Remove the secret first."
                .to_owned()
        }));
    }
    if let Some(auto_start) = insp.starts_by_itself {
        return Err(format!(
            "Holds {auto_start}, which an agent would start by itself; Mixtape doesn't bring it in."
        ));
    }
    Ok(tree)
}

/// Reads an outside skill's real folder, which must be in the login's home.
pub(crate) fn read_source(s: &AppState, item: &OutsideSkill) -> Result<Tree, String> {
    read_source_with(s, item, false)
}

/// Where an imported skill goes: Global (private), or the project it was found in.
pub(crate) fn destination(
    s: &AppState,
    item: &OutsideSkill,
    to: &str,
) -> Result<(RepoKind, PathBuf, String), String> {
    if to.is_empty() || to == "private" {
        return Ok((
            RepoKind::Knowledge,
            s.sources.knowledge.clone(),
            format!("skills/{}", item.name),
        ));
    }
    let project = item
        .project
        .as_ref()
        .filter(|p| p.as_str() == to)
        .ok_or_else(|| "A skill goes to Global or to the project it was found in.".to_owned())?;
    let root = s
        .sources
        .projects
        .iter()
        .find(|p| &p.name == project)
        .map(|p| p.root.clone())
        .ok_or_else(|| GONE.to_owned())?;
    Ok((
        RepoKind::Project(project.clone()),
        root,
        format!(".agents/skills/{}", item.name),
    ))
}

// ---------------------------------------------------------------- handlers

#[derive(Debug, Default, Deserialize)]
pub(crate) struct ItemForm {
    #[serde(default)]
    pub(crate) csrf: String,
    #[serde(default)]
    key: String,
    /// For a skill: `private` or the project it was found in.
    #[serde(default)]
    to: String,
    /// For a hook: its folder name under `hooks/`.
    #[serde(default)]
    name: String,
    /// For memory: the project-scoped page to go back to.
    #[serde(default)]
    scope: String,
    /// For a note whose name Mixtape has: use this machine's copy.
    #[serde(default)]
    replace: Option<String>,
    /// For a tool-owned hook or skill: explicit owner opt-in (`"1"` / `"true"` / `"on"`).
    #[serde(default)]
    allow_tool: Option<String>,
    /// Single-use passkey confirmation grant when required (e.g. copying a tool skill).
    #[serde(default)]
    grant: String,
}

change::csrf_form! {
    #[derive(Debug, Default)]
    pub(crate) struct RemoteHookForm {
        #[serde(default)]
        grant: String,
        #[serde(default)]
        machine: String,
        #[serde(default)]
        harness: String,
        #[serde(default)]
        key: String,
        #[serde(default)]
        name: String,
        #[serde(default)]
        has_machine_only: Option<String>,
        #[serde(default)]
        machine_only: Option<String>,
    }
}

pub(crate) fn refuse(headers: &HeaderMap, msg: impl Into<String>) -> Response {
    ChangeError::Refused(msg.into()).into_response(headers)
}

/// A fresh read of the store and this machine, for re-finding what a request names.
pub(crate) async fn fresh(s: &AppState) -> Result<Arc<Snapshot>, AppError> {
    s.invalidate().await;
    s.snapshot().await
}

pub(crate) async fn commit(
    s: &AppState,
    headers: &HeaderMap,
    csrf: &str,
    plans: Vec<Plan>,
    next: &str,
) -> Response {
    let (repos, apply) = to_change(plans);
    match change::commit_change(s, headers, csrf, repos, apply).await {
        Ok(outcome) => change::respond(s, headers, &outcome, next).await,
        Err(e) => e.into_response(headers),
    }
}

fn with_done(path: &str, done: &str) -> String {
    let sep = if path.contains('?') { '&' } else { '?' };
    format!("{path}{sep}done={done}")
}

/// Brings one outside skill into Mixtape (owner skills directly, or tool-managed skills
/// when `allow_tool=1` with a passkey confirmation grant).
pub(crate) async fn bring_skill(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<ItemForm>>,
) -> Response {
    let f = &owner.body.0;
    let allow_tool = matches!(f.allow_tool.as_deref(), Some("1" | "true" | "on"));
    if allow_tool
        && let Err(e) =
            owner.require_grant(&headers, &f.grant, crate::edit::CONFIRM_IMPORT_TOOL_SKILL)
    {
        return change::form_error(&headers, e);
    }
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let Some(item) = snap.outside.skills.iter().find(|x| x.key == f.key) else {
        return refuse(&headers, GONE);
    };
    let blocked = if allow_tool {
        item.hard_blocked()
    } else {
        item.blocked()
    };
    if let Some(reason) = blocked {
        return refuse(&headers, format!("{reason}; Mixtape doesn't bring it in."));
    }
    match &item.clash {
        Some(c) if c.same => {
            return change::respond(
                &s,
                &headers,
                &Outcome::Unchanged,
                &with_done("/skills", "already"),
            )
            .await;
        }
        Some(_) => {
            return axum::response::Redirect::to(&format!(
                "/import/compare?key={}",
                query(&item.key)
            ))
            .into_response();
        }
        None => {}
    }
    let (kind, root, rel) = match destination(&s, item, &f.to) {
        Ok(d) => d,
        Err(m) => return refuse(&headers, m),
    };
    let tree = match read_source_with(&s, item, allow_tool) {
        Ok(t) => t,
        Err(m) => return refuse(&headers, m),
    };
    let skipped = tree.skipped.len();
    let plan = Plan {
        kind,
        root,
        message: format!("Bring {} into Mixtape from {}", item.name, item.entries[0]),
        writes: vec![Write::Tree {
            rel,
            tree,
            replace: false,
        }],
    };
    let next = if skipped > 0 {
        with_done("/skills", &format!("skipped-{skipped}"))
    } else {
        "/skills".to_owned()
    };
    commit(&s, &headers, &f.csrf, vec![plan], &next).await
}

/// Replaces Mixtape's copy of a same-named skill with this machine's ("Take theirs").
pub(crate) async fn take_theirs(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let Some(item) = snap.outside.skills.iter().find(|x| x.key == f.key) else {
        return refuse(&headers, GONE);
    };
    let Some(clash) = item.clash.as_ref().filter(|c| !c.same) else {
        return refuse(&headers, GONE);
    };
    if let Some(reason) = item.blocked() {
        return refuse(&headers, format!("{reason}; Mixtape doesn't bring it in."));
    }
    let (kind, root, rel) = match &clash.home {
        SkillHome::Private => (
            RepoKind::Knowledge,
            s.sources.knowledge.clone(),
            format!("skills/{}", item.name),
        ),
        SkillHome::Public => match &s.sources.public_skills {
            Some(p) => (RepoKind::PublicSkills, p.clone(), item.name.clone()),
            None => return refuse(&headers, GONE),
        },
        SkillHome::Project(p) => match s.sources.projects.iter().find(|x| &x.name == p) {
            Some(x) => (
                RepoKind::Project(p.clone()),
                x.root.clone(),
                format!(".agents/skills/{}", item.name),
            ),
            None => return refuse(&headers, GONE),
        },
    };
    let tree = match read_source(&s, item) {
        Ok(t) => t,
        Err(m) => return refuse(&headers, m),
    };
    let plan = Plan {
        kind,
        root,
        message: format!(
            "Take {}'s copy of {} into Mixtape",
            item.entries[0], item.name
        ),
        writes: vec![Write::Tree {
            rel,
            tree,
            replace: true,
        }],
    };
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![plan],
        &with_done("/skills", "theirs"),
    )
    .await
}

/// Brings every plain outside skill into Global (hub-local owner skills + ready non-tool,
/// non-flagged, non-script, secret-clean remote skill proposals), as one atomic commit.
/// Never touches tool-managed skills unless explicitly chosen individually, and requires
/// a single-use passkey confirmation grant whenever remote skill proposals are included.
#[allow(clippy::too_many_lines)]
pub(crate) async fn bring_all_skills(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<ItemForm>>,
) -> Response {
    let f = &owner.body.0;
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let mut names = BTreeSet::new();
    let mut writes = Vec::new();
    let mut skipped = 0usize;
    let mut approved_ids = Vec::new();

    for item in snap.outside.skills.iter().filter(|x| plain_import(x)) {
        if !names.insert(item.name.clone()) {
            continue;
        }
        let Ok(tree) = read_source(&s, item) else {
            continue;
        };
        skipped += tree.skipped.len();
        writes.push(Write::Tree {
            rel: format!("skills/{}", item.name),
            tree,
            replace: false,
        });
    }

    let (remote, _) = remote_skill_rows(&s, &snap);
    for r in remote {
        if r.state != "ready"
            || r.proposal_id.is_empty()
            || !r.tool_owner.is_empty()
            || r.has_flags
            || r.has_secret
            || r.has_scripts
        {
            continue;
        }
        let Some(stored) = owner.w.proposals.get_waiting(&r.proposal_id) else {
            continue;
        };
        if crate::proposals::validate(&stored.proposal).is_err() {
            continue;
        }
        let dest = mixtape_core::proposal::destination(&stored.proposal);
        if std::fs::symlink_metadata(s.sources.knowledge.join(&dest)).is_ok() {
            continue;
        }
        let Ok(files) = stored.files() else {
            continue;
        };
        let tree = Tree {
            files: files
                .into_iter()
                .map(|(path, bytes, executable)| library::TreeFile {
                    rel: path.into(),
                    bytes,
                    executable,
                })
                .collect(),
            skipped: Vec::new(),
        };
        // Re-inspect the actual staged proposal bytes on the hub — never trust client-supplied
        // report flags (`has_flags` / `has_scripts`) to gate bulk import.
        let insp = outside::inspect_skill_tree(&tree);
        if insp.has_secret || insp.has_flags || insp.has_scripts || insp.starts_by_itself.is_some()
        {
            continue;
        }
        if !names.insert(stored.proposal.name.clone()) {
            continue;
        }
        writes.push(Write::Tree {
            rel: dest,
            tree,
            replace: false,
        });
        approved_ids.push(stored.id);
    }

    if !approved_ids.is_empty()
        && let Err(e) =
            owner.require_grant(&headers, &f.grant, crate::edit::CONFIRM_IMPORT_ALL_SKILLS)
    {
        return change::form_error(&headers, e);
    }

    if writes.is_empty() {
        return change::respond(&s, &headers, &Outcome::Unchanged, "/skills").await;
    }
    let message = format!(
        "Bring {} into Mixtape",
        plural(writes.len(), "skill", "skills")
    );
    let next = if skipped > 0 {
        with_done("/skills", &format!("skipped-{skipped}"))
    } else {
        with_done("/skills", "imported")
    };
    let (repos, apply) = to_change(vec![knowledge(&s, writes, message)]);
    match change::commit_change(&s, &headers, &f.csrf, repos, apply).await {
        Ok(outcome) => {
            for id in approved_ids {
                let _ = owner.w.proposals.decide(
                    &id,
                    mixtape_core::proposal::State::Approved,
                    "Brought into Mixtape.",
                    crate::clients::now(),
                );
            }
            if !s.sources.knowledge.as_os_str().is_empty() {
                s.ui_events.bump();
            }
            change::respond(&s, &headers, &outcome, &next).await
        }
        Err(e) => e.into_response(&headers),
    }
}

/// Plans bringing the outside skills that come in plainly (one copy, no clash) into
/// Global, as one commit: every one, or only those called `name`. `Ok(None)`: nothing to
/// bring. The second value counts files left out (links, oversized). Shared by the page's
/// Bring all and the CLI.
pub(crate) fn plan_bring_skills(
    s: &AppState,
    snap: &Snapshot,
    name: Option<&str>,
) -> Result<Option<(Plan, usize)>, String> {
    plan_bring_skills_with(s, snap, name, false)
}

/// Like [`plan_bring_skills`], optionally allowing explicit opt-in for `Origin::Tool` skills.
pub(crate) fn plan_bring_skills_with(
    s: &AppState,
    snap: &Snapshot,
    name: Option<&str>,
    allow_tool: bool,
) -> Result<Option<(Plan, usize)>, String> {
    let mut names = BTreeSet::new();
    let mut writes = Vec::new();
    let mut skipped = 0;
    for item in snap.outside.skills.iter().filter(|x| {
        let ok = if allow_tool {
            !x.kept && x.hard_blocked().is_none() && x.clash.is_none()
        } else {
            plain_import(x)
        };
        ok && name.is_none_or(|n| x.name == n || x.key == n)
    }) {
        if !names.insert(item.name.clone()) {
            continue;
        }
        let tree = read_source_with(s, item, allow_tool)?;
        skipped += tree.skipped.len();
        writes.push(Write::Tree {
            rel: format!("skills/{}", item.name),
            tree,
            replace: false,
        });
    }
    if writes.is_empty() {
        return Ok(None);
    }
    let message = match name {
        Some(n) => format!("Bring {n} into Mixtape from this machine"),
        None => format!(
            "Bring {} into Mixtape",
            plural(
                writes.len(),
                "skill from this machine",
                "skills from this machine"
            )
        ),
    };
    Ok(Some((knowledge(s, writes, message), skipped)))
}

fn memory_next(snap: &Snapshot, scope: &str) -> String {
    match views::resolve_scope(snap, scope) {
        Scope::Global => "/memory".to_owned(),
        Scope::Project(p) => format!("/memory?scope={p}"),
    }
}

/// The writes that bring `files` of one project's Claude Code notes into the store:
/// each note byte for byte, and the index recording which machine they came from.
pub(crate) fn note_writes(
    s: &AppState,
    group: &outside::ProjectNotes,
    files: &[String],
) -> Result<Vec<Write>, String> {
    let tree = library::read_tree(&group.folder)
        .map_err(|e| format!("{} can't be read: {e}.", group.shown))?;
    let base = format!("memory/projects/{}", group.project);
    let mut writes = Vec::new();
    for file in files {
        let f = tree
            .files
            .iter()
            .find(|t| t.rel.to_str() == Some(file.as_str()))
            .ok_or_else(|| GONE.to_owned())?;
        writes.push(Write::File {
            rel: format!("{base}/{file}"),
            bytes: f.bytes.clone(),
        });
    }
    // A Claude Code folder with its own index.md keeps it; Mixtape then records nothing.
    let own_index = group.notes.iter().any(|n| n.file == outside::NOTES_INDEX);
    if !own_index {
        let at = s.sources.knowledge.join(&base).join(outside::NOTES_INDEX);
        let existing = std::fs::symlink_metadata(&at)
            .ok()
            .filter(|m| m.is_file() && m.len() <= 1024 * 1024)
            .and_then(|_| std::fs::read_to_string(&at).ok());
        let index =
            outside::notes_index(existing.as_deref(), group.project.as_str(), &s.hub, files);
        if existing.as_deref() != Some(index.as_str()) {
            writes.push(Write::File {
                rel: format!("{base}/{}", outside::NOTES_INDEX),
                bytes: index.into_bytes(),
            });
        }
    }
    Ok(writes)
}

/// Brings one of Claude Code's notes into the store.
pub(crate) async fn bring_note(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let found = snap.outside.memory.iter().find_map(|g| {
        g.notes
            .iter()
            .find(|n| n.key == f.key && !n.kept)
            .map(|n| (g, n))
    });
    let Some((group, note)) = found else {
        return refuse(&headers, GONE);
    };
    let default_next = with_done(&memory_next(&snap, &f.scope), "notes");
    match note.state {
        NoteState::Same => {
            return change::respond(&s, &headers, &Outcome::Unchanged, &default_next).await;
        }
        NoteState::Differs if f.replace.is_none() => {
            return refuse(
                &headers,
                format!(
                    "Mixtape has another {} for {}. Use this machine's copy, or keep Mixtape's and remove this one by hand.",
                    note.file, group.project
                ),
            );
        }
        NoteState::New | NoteState::Differs => {}
    }
    let writes = match note_writes(&s, group, std::slice::from_ref(&note.file)) {
        Ok(w) => w,
        Err(m) => return refuse(&headers, m),
    };
    let next = if f.to == "detail" && !matches!(note.file.as_str(), "index.md" | "MEMORY.md") {
        let note_name = snap
            .catalog
            .memory
            .iter()
            .find(|m| m.scope == Scope::Project(group.project.clone()) && m.file == note.file)
            .map_or_else(
                || {
                    note.file
                        .strip_suffix(".md")
                        .unwrap_or(&note.file)
                        .to_owned()
                },
                |m| m.name.clone(),
            );
        with_done(
            &format!(
                "/memory/{}?scope={}",
                crate::library::pct(&note_name),
                group.project
            ),
            "notes",
        )
    } else {
        default_next
    };
    let message = format!(
        "Bring Claude Code's note {} on {} into Mixtape",
        note.file, group.project
    );
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![knowledge(&s, writes, message)],
        &next,
    )
    .await
}

/// Brings one hub-local stray Claude Code note into Global `memory/<slug>.md`
/// (`POST /import/stray-note`).
pub(crate) async fn bring_stray_note(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let found = snap.outside.stray_memory.iter().find_map(|g| {
        g.items
            .iter()
            .find(|n| n.key == f.key && !n.kept)
            .map(|n| (g, n))
    });
    let Some((group, note)) = found else {
        return refuse(&headers, GONE);
    };
    if let Some(why) = &note.blocked {
        return refuse(&headers, format!("{why}; Mixtape doesn't bring it in."));
    }
    let next = with_done("/memory", "imported");
    match note.state {
        NoteState::Same => {
            return change::respond(&s, &headers, &Outcome::Unchanged, &next).await;
        }
        NoteState::Differs if f.replace.is_none() => {
            return refuse(
                &headers,
                format!(
                    "Mixtape already has a Global note memory/{}.md. Use this machine's copy, or keep Mixtape's.",
                    note.slug
                ),
            );
        }
        NoteState::New | NoteState::Differs => {}
    }
    let bytes = match outside::read_stray_note(&s.sources.home, &group.key, &note.file) {
        Ok(b) => b,
        Err(m) => return refuse(&headers, m),
    };
    let Ok(text) = std::str::from_utf8(&bytes) else {
        return refuse(&headers, "That note isn't valid UTF-8 text.");
    };
    if let Some(line) = mixtape_core::catalog::secret::secret_line(text) {
        return refuse(
            &headers,
            format!(
                "{} looks like it holds a secret (line {line}); secrets never go in git.",
                note.file
            ),
        );
    }
    let rel = format!("memory/{}.md", note.slug);
    let label = stray_name(&group.key, &s.sources.home);
    let message = format!(
        "Bring Claude Code's note {} ({label}) into Global memory",
        note.file
    );
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![knowledge(&s, vec![Write::File { rel, bytes }], message)],
        &next,
    )
    .await
}

/// Brings every clean new note in (local project notes, local stray notes into Global,
/// plus clean staged non-replacing remote note proposals) as one atomic commit.
pub(crate) async fn bring_all_notes(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let scope = views::resolve_scope(&snap, &f.scope);
    let next = with_done(&memory_next(&snap, &f.scope), "notes");
    match plan_bring_notes_with_remote(&s, &snap, &scope, None) {
        Err(m) => refuse(&headers, m),
        Ok(None) => change::respond(&s, &headers, &Outcome::Unchanged, &next).await,
        Ok(Some((plan, approved_ids))) => {
            let (repos, apply) = to_change(vec![plan]);
            match change::commit_change(&s, &headers, &f.csrf, repos, apply).await {
                Ok(outcome) => {
                    for id in approved_ids {
                        let _ = w.proposals.decide(
                            &id,
                            mixtape_core::proposal::State::Approved,
                            "Brought into Mixtape.",
                            crate::clients::now(),
                        );
                    }
                    s.ui_events.bump();
                    change::respond(&s, &headers, &outcome, &next).await
                }
                Err(e) => e.into_response(&headers),
            }
        }
    }
}

/// Plans bringing all clean new notes (local project notes, local stray notes when Global,
/// and clean non-replacing remote staged `Kind::Note` proposals) as one Knowledge commit.
///
/// Returns `(Plan, approved_proposal_ids)`.
#[allow(clippy::too_many_lines)]
pub(crate) fn plan_bring_notes_with_remote(
    s: &AppState,
    snap: &Snapshot,
    scope: &Scope,
    name: Option<&str>,
) -> Result<Option<(Plan, Vec<String>)>, String> {
    let pending = crate::proposal_review::pending_notes(s);
    let mut writes = Vec::new();
    let mut seen_rels: BTreeSet<String> = BTreeSet::new();
    let mut approved_ids = Vec::new();
    let mut count = 0usize;

    for group in &snap.outside.memory {
        if scope.project().is_some_and(|p| p != &group.project) {
            continue;
        }
        let files: Vec<String> = group
            .notes
            .iter()
            .filter(|n| !n.kept && n.state == NoteState::New)
            .filter(|n| {
                name.is_some() || !pending.contains(group.project.as_str(), &n.file, &group.shown)
            })
            .filter(|n| {
                name.is_none_or(|w| {
                    n.file == w
                        || n.file.strip_suffix(".md") == Some(w)
                        || format!("{}/{}", group.project, n.file) == w
                        || n.key == w
                })
            })
            .map(|n| n.file.clone())
            .collect();
        if files.is_empty() {
            continue;
        }
        let group_writes = note_writes(s, group, &files)?;
        for w in group_writes {
            seen_rels.insert(w.rel().to_owned());
            writes.push(w);
        }
        count += files.len();
    }

    if scope == &Scope::Global {
        for stray in &snap.outside.stray_memory {
            for note in stray
                .items
                .iter()
                .filter(|n| !n.kept && n.state == NoteState::New && n.blocked.is_none())
                .filter(|n| name.is_some() || !pending.contains("", &n.file, &stray.shown))
                .filter(|n| {
                    name.is_none_or(|w| {
                        n.key == w
                            || n.shown == w
                            || n.file == w
                            || n.slug.as_str() == w
                            || format!("{}/{}", stray.key, n.file) == w
                    })
                })
            {
                let rel = format!("memory/{}.md", note.slug);
                if !seen_rels.insert(rel.clone()) {
                    continue;
                }
                let bytes = outside::read_stray_note(&s.sources.home, &stray.key, &note.file)?;
                let Ok(text) = std::str::from_utf8(&bytes) else {
                    continue;
                };
                if mixtape_core::catalog::secret::secret_line(text).is_some() {
                    continue;
                }
                writes.push(Write::File { rel, bytes });
                count += 1;
            }
        }
    }

    // Also include clean, non-replacing staged remote `Kind::Note` proposals matching scope.
    let (remote, _) = remote_memory_rows(s, scope, &snap.catalog.placements.keep);
    if let Some(w) = &s.writer {
        for r in remote {
            if r.state != "new" || r.proposal_id.is_empty() {
                continue;
            }
            if name.is_some_and(|n| {
                r.file != n
                    && r.key != n
                    && r.keep_key != n
                    && r.shown != n
                    && format!("{}/{}", r.project, r.file) != n
            }) {
                continue;
            }
            let Some(stored) = w.proposals.get_waiting(&r.proposal_id) else {
                continue;
            };
            if crate::proposals::validate(&stored.proposal).is_err() {
                continue;
            }
            let Ok(files) = stored.files() else {
                continue;
            };
            let Some((file_name, bytes, _)) = files.into_iter().next() else {
                continue;
            };
            let dest = mixtape_core::proposal::destination(&stored.proposal);
            let rel = if dest.is_empty() {
                file_name
            } else {
                format!("{dest}/{file_name}")
            };
            if std::fs::symlink_metadata(s.sources.knowledge.join(&rel)).is_ok()
                || !seen_rels.insert(rel.clone())
            {
                continue;
            }
            writes.push(Write::File { rel, bytes });
            approved_ids.push(stored.id);
            count += 1;
        }
    }

    if writes.is_empty() {
        return Ok(None);
    }
    let message = format!(
        "Bring {} into Mixtape",
        plural(count, "Claude Code note", "Claude Code notes")
    );
    Ok(Some((knowledge(s, writes, message), approved_ids)))
}

/// Plans bringing Claude Code's new local project notes into the store as one commit.
pub(crate) fn plan_bring_notes(
    s: &AppState,
    snap: &Snapshot,
    scope: &Scope,
    name: Option<&str>,
) -> Result<Option<Plan>, String> {
    let pending = crate::proposal_review::pending_notes(s);
    let mut writes = Vec::new();
    let mut count = 0;
    for group in &snap.outside.memory {
        if scope.project().is_some_and(|p| p != &group.project) {
            continue;
        }
        let files: Vec<String> = group
            .notes
            .iter()
            .filter(|n| !n.kept && n.state == NoteState::New)
            .filter(|n| {
                name.is_some() || !pending.contains(group.project.as_str(), &n.file, &group.shown)
            })
            .filter(|n| {
                name.is_none_or(|w| {
                    n.file == w
                        || n.file.strip_suffix(".md") == Some(w)
                        || format!("{}/{}", group.project, n.file) == w
                })
            })
            .map(|n| n.file.clone())
            .collect();
        if files.is_empty() {
            continue;
        }
        count += files.len();
        writes.extend(note_writes(s, group, &files)?);
    }
    if writes.is_empty() {
        return Ok(None);
    }
    let message = format!(
        "Bring {} into Mixtape",
        plural(count, "Claude Code note", "Claude Code notes")
    );
    Ok(Some(knowledge(s, writes, message)))
}

/// Merges every clean, non-kept local outside instruction file plus every clean waiting
/// remote `Kind::Instruction` proposal into Global `AGENTS.md` in one atomic commit
/// (`POST /import/instructions`).
pub(crate) async fn bring_all_instructions(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let keep = &snap.catalog.placements.keep;
    let mut writes = Vec::new();
    let mut approved_ids = Vec::new();

    for item in mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, keep)
    {
        if item.kept || item.already_in_global || item.blocked.is_some() || item.has_secret {
            continue;
        }
        let Ok(own) = mixtape_fs::outside_instructions::read_own_text(&item, &s.sources.knowledge)
        else {
            continue;
        };
        writes.push(Write::AppendInstruction {
            source_label: item.shown.clone(),
            text: own,
        });
    }

    let (remote, _) = crate::views::remote_own_rows(&s, keep);
    for r in remote {
        if r.state != "new" || r.proposal_id.is_empty() {
            continue;
        }
        let Some(stored) = w.proposals.get_waiting(&r.proposal_id) else {
            continue;
        };
        if crate::proposals::validate(&stored.proposal).is_err() {
            continue;
        }
        let Ok(files) = stored.files() else {
            continue;
        };
        let Some((_, bytes, _)) = files.into_iter().next() else {
            continue;
        };
        let Ok(own) = String::from_utf8(bytes) else {
            continue;
        };
        writes.push(Write::AppendInstruction {
            source_label: format!("{} on {}", r.shown, r.machine),
            text: own,
        });
        approved_ids.push(stored.id);
    }

    let next = with_done("/instructions", "instruction-merged");
    if writes.is_empty() {
        return change::respond(&s, &headers, &Outcome::Unchanged, &next).await;
    }
    let message = format!(
        "Merge {} into Global AGENTS.md",
        plural(writes.len(), "instruction file", "instruction files")
    );
    let (repos, apply) = to_change(vec![knowledge(&s, writes, message)]);
    match change::commit_change(&s, &headers, &f.csrf, repos, apply).await {
        Ok(outcome) => {
            for id in approved_ids {
                let _ = w.proposals.decide(
                    &id,
                    mixtape_core::proposal::State::Approved,
                    "Merged into Global AGENTS.md.",
                    crate::clients::now(),
                );
            }
            s.ui_events.bump();
            change::respond(&s, &headers, &outcome, &next).await
        }
        Err(e) => e.into_response(&headers),
    }
}

/// The writes for one hook: `hooks/<name>/hook.toml` and its script.
/// When the command runs a script in the home folder, the script is copied in beside
/// `run.sh`, which calls the copy; a command that names anything else that can't be carried
/// is limited to `machine` (the hub's).
fn hook_writes(
    snap: &Snapshot,
    hook: &OutsideHook,
    name: &str,
    machine: &Result<String, String>,
    allow_tool: bool,
) -> Result<Vec<Write>, String> {
    let blocked = if allow_tool {
        hook_hard_blocked(hook, machine)
    } else {
        hook_blocked(hook, machine)
    };
    if let Some(reason) = blocked {
        return Err(format!("{reason}; Mixtape doesn't bring it in."));
    }
    let slug = Slug::new(name)
        .map_err(|_| "A hook's name is lowercase a-z, 0-9 and hyphens.".to_owned())?;
    let taken = snap
        .catalog
        .hooks
        .iter()
        .any(|h| h.scope == Scope::Global && h.name == slug);
    if taken {
        return Err(format!(
            "Mixtape has a hook called {slug} already; pick another name."
        ));
    }
    let manifest = outside::hook_manifest(hook, machine.as_deref().unwrap_or_default())?;
    let file = |rel: &str, text: String, executable: bool| library::TreeFile {
        rel: PathBuf::from(rel),
        bytes: text.into_bytes(),
        executable,
    };
    let mut files = vec![
        file("hook.toml", manifest, false),
        file(outside::HOOK_SCRIPT, outside::hook_script(hook), true),
    ];
    files.extend(hook.carry.file.clone());
    Ok(vec![Write::Tree {
        rel: format!("hooks/{slug}"),
        tree: Tree {
            files,
            skipped: Vec::new(),
        },
        replace: false,
    }])
}

/// Brings one hook into Mixtape under the name the owner gave it.
pub(crate) async fn bring_hook(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let Some(hook) = snap
        .outside
        .hooks
        .iter()
        .find(|h| h.key == f.key && !h.kept)
    else {
        return refuse(&headers, GONE);
    };
    let name = if f.name.trim().is_empty() {
        hook.name.clone()
    } else {
        f.name.trim().to_owned()
    };
    let allow_tool = matches!(f.allow_tool.as_deref(), Some("1" | "true" | "on"));
    let writes = match hook_writes(&snap, hook, &name, &s.this_machine(), allow_tool) {
        Ok(w) => w,
        Err(m) => return refuse(&headers, m),
    };
    let message = format!("Bring the hook {name} into Mixtape from {}", hook.config);
    let done = if hook.cleanup_notice().is_some() {
        "hook-manual"
    } else {
        "hook"
    };
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![knowledge(&s, writes, message)],
        &with_done("/hooks", done),
    )
    .await
}

/// Validates that a remote outside hook can be directly imported into Mixtape, returning its
/// resolved `HookEvent` and trimmed command.
fn validate_remote_hook(
    harness: mixtape_core::kernel::HarnessKind,
    hook: &mixtape_core::distribution::OutsideHookSummary,
) -> Result<(mixtape_core::catalog::HookEvent, &str), String> {
    use mixtape_core::distribution::command_holds_secret;
    use mixtape_core::kernel::HarnessKind;

    if let Some(reason) = hook.effective_hard_blocked() {
        return Err(format!("{reason}; Mixtape doesn't bring it in."));
    }
    if let Some(project) = outside::project_of_config(&hook.config) {
        return Err(format!(
            "Belongs to project {project}; project hooks stay in their repo; Mixtape doesn't bring it in."
        ));
    }
    let command = hook.command.trim();
    if command.is_empty() {
        return Err(GONE.to_owned());
    }
    if command.contains(mixtape_core::catalog::secret::HIDDEN) || command.ends_with('…') {
        return Err(
            "Command was shortened or contains a secret — run `mxtp hooks propose` on that machine or paste it in New hook."
                .to_owned(),
        );
    }
    if command_holds_secret(command)
        || mixtape_core::catalog::secret::secret_line(command).is_some()
    {
        return Err(
            "Holds what looks like a secret; secrets never go in git. Move it to an environment variable first."
                .to_owned(),
        );
    }
    let event = outside::mixtape_event(&hook.event)
        .ok_or_else(|| format!("Mixtape has no {} event.", hook.event))?;
    match harness {
        HarnessKind::ClaudeCode
        | HarnessKind::Codex
        | HarnessKind::Gemini
        | HarnessKind::Grok
        | HarnessKind::Copilot => Ok((event, command)),
        HarnessKind::Antigravity if mixtape_harness::hooks::antigravity_event(event).is_some() => {
            Ok((event, command))
        }
        HarnessKind::Antigravity => Err(format!(
            "Mixtape doesn't write {} hooks for Antigravity yet.",
            hook.event
        )),
        other => Err(format!(
            "Mixtape doesn't write {}'s hooks yet.",
            other.display_name()
        )),
    }
}

/// Pure planner for bringing one remote machine's reported outside hook into Knowledge.
/// Never takes form-supplied command/event/matcher: every hook field comes from the
/// paired machine's stored report and is validated through [`crate::hook_ops::checked`].
pub(crate) fn plan_remote_hook(
    knowledge_root: &Path,
    catalog: &mixtape_core::catalog::Catalog,
    machine: &str,
    harness: mixtape_core::kernel::HarnessKind,
    hook: &mixtape_core::distribution::OutsideHookSummary,
    name: &str,
    machine_only: bool,
) -> Result<(Plan, bool), String> {
    use std::fmt::Write as _;

    use mixtape_fs::hook_files::Fields;

    let (event, command) = validate_remote_hook(harness, hook)?;

    let slug = Slug::new(name.trim())
        .map_err(|_| "A hook's name is lowercase a-z, 0-9 and hyphens.".to_owned())?;
    let rel = format!("hooks/{slug}");
    let taken = catalog
        .hooks
        .iter()
        .any(|h| h.scope == Scope::Global && h.name == slug)
        || std::fs::symlink_metadata(knowledge_root.join(&rel)).is_ok();
    if taken {
        return Err(format!(
            "Mixtape has a hook called {slug} already; pick another name."
        ));
    }

    let cleanup_notice = outside::cleanup_notice_for(harness, &hook.config);
    let config_label = if hook.config.trim().is_empty() {
        "config"
    } else {
        hook.config.trim()
    };
    let matcher = if event.takes_matcher() {
        hook.matcher
            .as_deref()
            .map(str::trim)
            .filter(|m| !m.is_empty())
            .map(str::to_owned)
    } else {
        None
    };
    let fields = Fields {
        description: format!(
            "Brought in from {}'s {config_label} on {machine}",
            harness.display_name()
        ),
        event,
        matcher,
        run: outside::HOOK_SCRIPT.to_owned(),
        timeout: hook
            .timeout
            .and_then(mixtape_harness::hooks::normalize_timeout_secs),
        harnesses: Some(vec![harness]),
        replaces: cleanup_notice.is_none().then(|| command.to_owned()),
        machines: machine_only.then(|| vec![machine.to_owned()]),
        enabled: true,
    };
    let mut script = format!(
        "#!/bin/sh\n# Brought into Mixtape from {config_label} on {machine} ({}).\n",
        hook.event,
    );
    if let Some(notice) = &cleanup_notice {
        let _ = writeln!(script, "# Note: {notice}.");
    }
    let _ = writeln!(script, "{command}");

    let (manifest, checked_script) =
        crate::hook_ops::checked(&crate::hook_ops::HookInput { fields, script })
            .map_err(String::from)?;

    let file = |path: &str, text: String, executable: bool| library::TreeFile {
        rel: PathBuf::from(path),
        bytes: text.into_bytes(),
        executable,
    };
    let plan = Plan {
        kind: RepoKind::Knowledge,
        root: knowledge_root.to_path_buf(),
        writes: vec![Write::Tree {
            rel,
            tree: Tree {
                files: vec![
                    file("hook.toml", manifest, false),
                    file(outside::HOOK_SCRIPT, checked_script, true),
                ],
                skipped: Vec::new(),
            },
            replace: false,
        }],
        message: format!("Bring the hook {slug} into Mixtape from {machine}"),
    };
    Ok((plan, cleanup_notice.is_some()))
}

/// Brings one remote paired machine's reported outside hook into Mixtape (`POST /import/remote-hook`).
/// Passkey-confirmed via single-use grant `import_remote_hook` (Decision 0109); looks up the
/// hook exclusively from the hub's stored client reports and never trusts form-supplied commands.
pub(crate) async fn bring_remote_hook(
    State(s): State<AppState>,
    headers: HeaderMap,
    owner: Owner<Form<RemoteHookForm>>,
) -> Response {
    let f = &owner.body.0;
    if let Err(e) = owner.require_grant(&headers, &f.grant, crate::edit::CONFIRM_IMPORT_REMOTE_HOOK)
    {
        return change::form_error(&headers, e);
    }
    let Some(harness_kind) = mixtape_core::kernel::HarnessKind::ALL
        .into_iter()
        .find(|k| k.id() == f.harness.trim())
    else {
        return refuse(&headers, GONE);
    };
    let key = f.key.trim();
    if key.is_empty() || f.machine.trim().is_empty() {
        return refuse(&headers, GONE);
    }
    let clients = owner.w.clients.list();
    let found = clients.iter().find_map(|c| {
        if c.machine.eq_ignore_ascii_case(&s.hub)
            || !c.machine.eq_ignore_ascii_case(f.machine.trim())
        {
            return None;
        }
        let report = c.report.as_ref()?;
        report.harnesses.iter().find_map(|h| {
            (h.kind == harness_kind).then_some(())?;
            h.hooks_outside
                .iter()
                .find(|hk| !hk.key.is_empty() && hk.key == key)
                .map(|hk| (c.machine.clone(), hk.clone()))
        })
    });
    let Some((machine, hook)) = found else {
        return refuse(&headers, GONE);
    };
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    if snap.catalog.placements.keep.items.contains(&hook.key) {
        return refuse(&headers, GONE);
    }
    let name = if f.name.trim().is_empty() {
        if Slug::new(hook.name.as_str()).is_ok() {
            hook.name.clone()
        } else {
            outside::suggest_hook_name(harness_kind, &hook.event, &hook.command)
        }
    } else {
        f.name.trim().to_owned()
    };
    let machine_only = match f.machine_only.as_deref() {
        Some("1" | "on" | "true") => true,
        Some("0" | "off" | "false") => false,
        _ => f.has_machine_only.as_deref() != Some("1"),
    };
    let (plan, needs_manual_cleanup) = match plan_remote_hook(
        &s.sources.knowledge,
        &snap.catalog,
        &machine,
        harness_kind,
        &hook,
        &name,
        machine_only,
    ) {
        Ok(p) => p,
        Err(m) => return refuse(&headers, m),
    };
    let done = if needs_manual_cleanup {
        "hook-manual"
    } else {
        "hook"
    };
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![plan],
        &with_done("/hooks", done),
    )
    .await
}

/// Brings every hook that can come in, under their suggested names, as one commit.
pub(crate) async fn bring_all_hooks(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    match plan_bring_hooks(&s, &snap, None, false) {
        Err(m) => refuse(&headers, m),
        Ok(None) => change::respond(&s, &headers, &Outcome::Unchanged, "/hooks").await,
        Ok(Some(plan)) => {
            let machine = s.this_machine();
            let any_manual = snap.outside.hooks.iter().any(|h| {
                !h.kept && hook_blocked(h, &machine).is_none() && h.cleanup_notice().is_some()
            });
            let done = if any_manual { "hook-manual" } else { "hook" };
            commit(
                &s,
                &headers,
                &f.csrf,
                vec![plan],
                &with_done("/hooks", done),
            )
            .await
        }
    }
}

/// Plans bringing the hooks that can come in under their suggested names, as one commit:
/// every one, or only the one whose name or key matches `name`. When `allow_tool` is true,
/// tool-owned hooks without a hard block are included. `Ok(None)`: nothing to bring. Shared
/// by the page's Bring all and the CLI.
pub(crate) fn plan_bring_hooks(
    s: &AppState,
    snap: &Snapshot,
    name: Option<&str>,
    allow_tool: bool,
) -> Result<Option<Plan>, String> {
    let mut writes = Vec::new();
    let mut count = 0;
    let machine = s.this_machine();
    for hook in snap.outside.hooks.iter().filter(|h| {
        let blocked = if allow_tool {
            hook_hard_blocked(h, &machine)
        } else {
            hook_blocked(h, &machine)
        };
        !h.kept && blocked.is_none() && name.is_none_or(|n| h.name == n || h.key == n)
    }) {
        writes.extend(hook_writes(snap, hook, &hook.name, &machine, allow_tool)?);
        count += 1;
    }
    if writes.is_empty() {
        return Ok(None);
    }
    let message = format!(
        "Bring {} into Mixtape",
        plural(count, "hook from this machine", "hooks from this machine")
    );
    Ok(Some(knowledge(s, writes, message)))
}

/// Deletes one hook from Mixtape (`POST /hooks/{scope}/{name}/delete`).
pub(crate) async fn delete_hook(
    State(s): State<AppState>,
    headers: HeaderMap,
    axum::extract::Path((scope, name)): axum::extract::Path<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let plan = match crate::hook_ops::plan_delete_hook(&s.sources, &snap.catalog, &scope, &name) {
        Ok(p) => p,
        Err(m) => return refuse(&headers, m),
    };
    commit(
        &s,
        &headers,
        &f.csrf,
        vec![plan],
        &with_done("/hooks", "hook-deleted"),
    )
    .await
}

/// Where a key's page is, for going back after Leave it outside.
fn page_of(key: &str) -> &'static str {
    if key.starts_with("hook:") {
        "/hooks"
    } else if key.starts_with("memory:") {
        "/memory"
    } else if key.starts_with("instruction:") {
        "/instructions"
    } else if key.starts_with("mcp:") {
        "/mcp"
    } else if key.starts_with("subagent:") {
        "/subagents"
    } else {
        "/skills"
    }
}

/// Whether `key` names an item outside Mixtape right now.
pub(crate) fn known_key(snap: &Snapshot, key: &str) -> bool {
    let o = &snap.outside;
    o.skills
        .iter()
        .any(|s| s.key == key || s.entries.iter().any(|e| format!("skill:{e}") == key))
        || o.hooks.iter().any(|h| h.key == key)
        || o.memory
            .iter()
            .any(|g| g.notes.iter().any(|n| n.key == key))
        || o.stray_memory
            .iter()
            .any(|g| g.items.iter().any(|n| n.key == key))
}

/// Whether `key` names a skill reported outside Mixtape by another paired machine
/// (`skill:<machine_lower>:<path>`).
fn known_remote_skill_key(hub: &str, clients: &[crate::clients::Client], key: &str) -> bool {
    if key.is_empty() || !key.starts_with("skill:") {
        return false;
    }
    clients.iter().any(|c| {
        !c.machine.eq_ignore_ascii_case(hub)
            && c.report.as_ref().is_some_and(|r| {
                r.outside.iter().any(|sk| {
                    mixtape_core::catalog::Keep::remote_key(
                        mixtape_core::catalog::KeepKind::Skill,
                        &c.machine,
                        &sk.path,
                    ) == key
                })
            })
    })
}

/// Whether `key` names a memory note reported outside Mixtape by another paired machine
/// (`memory:<machine_lower>:<shown>`).
fn known_remote_memory_key(hub: &str, clients: &[crate::clients::Client], key: &str) -> bool {
    if key.is_empty() || !key.starts_with("memory:") {
        return false;
    }
    clients.iter().any(|c| {
        !c.machine.eq_ignore_ascii_case(hub)
            && c.report.as_ref().is_some_and(|r| {
                r.memory_outside.iter().any(|m| {
                    mixtape_core::catalog::Keep::remote_key(
                        mixtape_core::catalog::KeepKind::Memory,
                        &c.machine,
                        &m.shown,
                    ) == key
                })
            })
    })
}

/// Whether `key` names an outside home instruction file on this machine or on another
/// paired machine (`instruction:<shown>` or `instruction:<machine_lower>:<shown>`).
fn known_instruction_key(s: &AppState, clients: &[crate::clients::Client], key: &str) -> bool {
    if key.is_empty() || !key.starts_with("instruction:") {
        return false;
    }
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    if mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, &keep)
        .into_iter()
        .any(|o| !o.kept && o.key == key)
    {
        return true;
    }
    let (remote, _) = crate::views::remote_own_rows(s, &keep);
    if remote.iter().any(|r| r.keep_key == key) {
        return true;
    }
    clients.iter().any(|c| {
        !c.machine.eq_ignore_ascii_case(&s.hub)
            && c.report.as_ref().is_some_and(|r| {
                r.harnesses.iter().any(|h| {
                    h.instructions_outside.iter().any(|i| {
                        mixtape_core::catalog::Keep::remote_key(
                            mixtape_core::catalog::KeepKind::Instruction,
                            &c.machine,
                            &i.shown,
                        ) == key
                    })
                })
            })
    })
}

/// Whether `key` names a hook reported outside Mixtape by another paired machine.
fn known_remote_hook_key(hub: &str, clients: &[crate::clients::Client], key: &str) -> bool {
    if key.is_empty() || !key.starts_with("hook:") {
        return false;
    }
    clients.iter().any(|c| {
        !c.machine.eq_ignore_ascii_case(hub)
            && c.report.as_ref().is_some_and(|r| {
                r.harnesses
                    .iter()
                    .any(|h| h.hooks_outside.iter().any(|hk| hk.key == key))
            })
    })
}

/// Whether `key` names an outside MCP server on this machine or on another paired machine.
fn known_mcp_key(s: &AppState, clients: &[crate::clients::Client], key: &str) -> bool {
    if key.is_empty() || !key.starts_with("mcp:") {
        return false;
    }
    let local = mixtape_fs::mcp::scan_outside(&s.sources.home)
        .into_iter()
        .any(|o| format!("mcp:{}:{}#{}", o.kind.id(), o.file, o.found.name) == key);
    if local {
        return true;
    }
    clients.iter().any(|c| {
        !c.machine.eq_ignore_ascii_case(&s.hub)
            && c.report.as_ref().is_some_and(|r| {
                let machine_lower = c.machine.to_ascii_lowercase();
                r.harnesses.iter().any(|h| {
                    h.mcp_outside.iter().any(|m| {
                        format!(
                            "mcp:{machine_lower}:{}:{}#{}",
                            h.kind.id(),
                            m.config,
                            m.name
                        ) == key
                    })
                })
            })
    })
}

/// Whether `key` names an outside subagent on this machine or on another paired machine.
fn known_subagent_key(s: &AppState, key: &str) -> bool {
    if key.is_empty() || !key.starts_with("subagent:") {
        return false;
    }
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    if mixtape_fs::subagents::outside(&s.sources.home, &s.sources.knowledge, &keep)
        .into_iter()
        .any(|o| !o.kept && o.key == key)
    {
        return true;
    }
    crate::subagent_pages::find_remote_keep(s, key).is_some()
}

/// "Leave it outside": records the item in `[keep]`, so it isn't offered again.
pub(crate) async fn keep(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<ItemForm>>,
) -> Response {
    let snap = match fresh(&s).await {
        Ok(snap) => snap,
        Err(e) => return e.into_response(),
    };
    let clients = w.clients.list();
    if !known_key(&snap, &f.key)
        && !known_remote_skill_key(&s.hub, &clients, &f.key)
        && !known_remote_hook_key(&s.hub, &clients, &f.key)
        && !known_remote_memory_key(&s.hub, &clients, &f.key)
        && !known_instruction_key(&s, &clients, &f.key)
        && !known_mcp_key(&s, &clients, &f.key)
        && !known_subagent_key(&s, &f.key)
    {
        return refuse(&headers, GONE);
    }
    let key = f.key.clone();
    let back = match page_of(&f.key) {
        "/memory" => memory_next(&snap, &f.scope),
        other => other.to_owned(),
    };
    let what = f.key.split_once(':').map_or(f.key.as_str(), |(_, w)| w);
    let what = what.split_once('#').map_or(what, |(w, _)| w);
    let message = format!("Leave {what} outside Mixtape");
    let plan = knowledge(
        &s,
        vec![Write::Placements(Box::new(move |p| {
            p.keep.items.insert(key.clone());
        }))],
        message,
    );
    commit(&s, &headers, &f.csrf, vec![plan], &with_done(&back, "kept")).await
}

// ---------------------------------------------------------------- compare

#[derive(Debug)]
pub struct FileLine {
    pub name: String,
    /// `same`, `differs`, `left` (only in the first copy) or `right`.
    pub state: &'static str,
    pub label: &'static str,
}

/// A section numeral: I, II, III...
#[must_use]
pub(crate) fn roman(n: usize) -> String {
    const NUMERALS: [(usize, &str); 9] = [
        (100, "C"),
        (90, "XC"),
        (50, "L"),
        (40, "XL"),
        (10, "X"),
        (9, "IX"),
        (5, "V"),
        (4, "IV"),
        (1, "I"),
    ];
    let mut n = n;
    let mut out = String::new();
    for (value, numeral) in NUMERALS {
        while n >= value {
            out.push_str(numeral);
            n -= value;
        }
    }
    out
}

#[derive(Debug)]
pub struct TextPair {
    pub num: String,
    pub name: String,
    pub left: String,
    pub right: String,
}

#[derive(Debug)]
pub struct Compare {
    pub left: String,
    pub right: String,
    pub files: Vec<FileLine>,
    pub texts: Vec<TextPair>,
    /// For an outside skill or subagent: the key Take theirs posts.
    pub key: Option<String>,
    /// Where Take this machine's posts.
    pub take: String,
    pub back: String,
}

const MAX_SHOWN: usize = 64 * 1024;

fn shown_text(bytes: &[u8]) -> String {
    let cut = &bytes[..bytes.len().min(MAX_SHOWN)];
    let mut text = String::from_utf8_lossy(cut).into_owned();
    if bytes.len() > MAX_SHOWN {
        text.push_str("\n…");
    }
    text
}

/// Compares two folders' files: which are the same, which differ, which only one has, and
/// the text of up to three that differ.
pub(crate) fn compare_trees(left: &Tree, right: &Tree) -> (Vec<FileLine>, Vec<TextPair>) {
    let names: BTreeSet<&Path> = left
        .files
        .iter()
        .chain(&right.files)
        .map(|f| f.rel.as_path())
        .collect();
    let mut files = Vec::new();
    let mut texts = Vec::new();
    for name in names {
        let l = left.files.iter().find(|f| f.rel == name);
        let r = right.files.iter().find(|f| f.rel == name);
        let (state, label) = match (l, r) {
            (Some(a), Some(b)) if a.bytes == b.bytes => ("same", "Same"),
            (Some(a), Some(b)) => {
                if texts.len() < 3 {
                    texts.push(TextPair {
                        num: roman(texts.len() + 2),
                        name: name.display().to_string(),
                        left: shown_text(&a.bytes),
                        right: shown_text(&b.bytes),
                    });
                }
                ("differs", "Differs")
            }
            (Some(_), None) => ("left", "Only Mixtape's"),
            _ => ("right", "Only this machine's"),
        };
        files.push(FileLine {
            name: name.display().to_string(),
            state,
            label,
        });
    }
    (files, texts)
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct CompareQuery {
    #[serde(default)]
    key: String,
}

#[derive(Template)]
#[template(path = "compare.html")]
pub(crate) struct ComparePage {
    pub(crate) page: Page,
    pub(crate) v: Compare,
}

/// Mixtape's copy of a skill beside the outside one of the same name.
pub(crate) async fn compare(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<CompareQuery>,
) -> Result<Html<String>, AppError> {
    let snap = s.snapshot().await?;
    let item = snap
        .outside
        .skills
        .iter()
        .find(|x| x.key == q.key)
        .ok_or(AppError::NotFound)?;
    let clash = item.clash.as_ref().ok_or(AppError::NotFound)?;
    let mixtape = outside::skill_folder(&s.sources, &clash.home, &item.name)
        .and_then(|p| library::read_tree(&p).ok())
        .ok_or(AppError::NotFound)?;
    let theirs = read_source(&s, item).map_err(AppError::Bad)?;
    let (files, texts) = compare_trees(&mixtape, &theirs);
    let page = s.page(
        &headers,
        "/skills",
        format!("Compare {}", item.name),
        &snap,
        &Scope::Global,
        false,
    );
    let home = match &clash.home {
        SkillHome::Private => "Global".to_owned(),
        SkillHome::Public => "Global, public".to_owned(),
        SkillHome::Project(p) => p.to_string(),
    };
    let v = Compare {
        left: format!("Mixtape's copy ({home})"),
        right: format!("This machine's, {}", item.shown_real),
        files,
        texts,
        key: Some(item.key.clone()),
        take: "/import/skill/theirs".to_owned(),
        back: "/skills".to_owned(),
    };
    Ok(Html(ComparePage { page, v }.render()?))
}

/// A project's copy of a skill beside the Global one, for Tidy up.
pub(crate) async fn compare_copies(
    s: &AppState,
    headers: &HeaderMap,
    project: &str,
    name: &str,
) -> Result<Html<String>, AppError> {
    let snap = s.snapshot().await?;
    let dup = snap
        .outside
        .duplicates
        .iter()
        .find(|d| d.project.as_str() == project && d.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let read = |home: &SkillHome| {
        outside::skill_folder(&s.sources, home, name).and_then(|p| library::read_tree(&p).ok())
    };
    let global = read(&dup.global).ok_or(AppError::NotFound)?;
    let local = read(&SkillHome::Project(dup.project.clone())).ok_or(AppError::NotFound)?;
    let (files, texts) = compare_trees(&global, &local);
    let page = s.page(
        headers,
        "/skills",
        format!("Compare {name}"),
        &snap,
        &Scope::Global,
        false,
    );
    let v = Compare {
        left: "Global's copy".to_owned(),
        right: format!("{project}'s copy"),
        files: files
            .into_iter()
            .map(|mut f| {
                f.label = match f.state {
                    "left" => "Only Global's",
                    "right" => "Only the project's",
                    _ => f.label,
                };
                f
            })
            .collect(),
        texts,
        key: None,
        take: String::new(),
        back: "/skills/tidy".to_owned(),
    };
    Ok(Html(ComparePage { page, v }.render()?))
}

crate::change::csrf_field!(ItemForm);

#[cfg(test)]
mod tests {
    #[test]
    fn claude_s_folder_names_read_without_the_home_path() {
        let home = std::path::Path::new("/home/me");
        assert_eq!(super::stray_name("-home-me-Projects-alpha", home), "alpha");
        assert_eq!(super::stray_name("-home-me-code-app", home), "app");
        assert_eq!(super::stray_name("-home-me-scratch", home), "scratch");
        assert_eq!(super::stray_name("-srv-x-Projects-old", home), "old");
        assert_eq!(super::stray_name("-Users-alice-beta", home), "beta");
        assert_eq!(super::stray_name("-opt-thing", home), "-opt-thing");
        assert_eq!(
            super::claude_project_label(
                "~/.claude/projects/-home-owner-Projects-foo/memory/MEMORY.md",
                home
            ),
            "foo"
        );
    }

    use super::*;

    #[test]
    fn done_codes_read_as_sentences() {
        assert!(
            done_text("skipped-2")
                .unwrap()
                .starts_with("2 entries inside the folder")
        );
        assert!(done_text("already").is_some());
        assert_eq!(done_text("<script>"), None);
    }

    #[test]
    fn comparing_trees_names_each_file() {
        let tree = |files: &[(&str, &str)]| Tree {
            files: files
                .iter()
                .map(|(n, b)| library::TreeFile {
                    rel: PathBuf::from(n),
                    bytes: b.as_bytes().to_vec(),
                    executable: false,
                })
                .collect(),
            skipped: Vec::new(),
        };
        let (files, texts) = compare_trees(
            &tree(&[("SKILL.md", "a"), ("x.sh", "1"), ("old", "o")]),
            &tree(&[("SKILL.md", "b"), ("x.sh", "1"), ("new", "n")]),
        );
        let states: Vec<(&str, &str)> = files.iter().map(|f| (f.name.as_str(), f.state)).collect();
        assert_eq!(
            states,
            [
                ("SKILL.md", "differs"),
                ("new", "right"),
                ("old", "left"),
                ("x.sh", "same")
            ]
        );
        assert_eq!(texts.len(), 1);
        assert_eq!(texts[0].num, "II");
        assert_eq!(roman(14), "XIV");
        assert_eq!(
            (texts[0].left.as_str(), texts[0].right.as_str()),
            ("a", "b")
        );
    }

    #[test]
    fn memory_outside_deduplicates_pending_proposals_and_hides_new_pill() {
        use mixtape_core::catalog::Catalog;
        use mixtape_fs::outside::{Note, Outside, ProjectNotes, StrayNotes};

        let mut outside = Outside::default();
        outside.memory.push(ProjectNotes {
            project: Slug::new("alpha").unwrap(),
            folder: PathBuf::from("/home/me/.claude/projects/-home-me-Projects-alpha/memory"),
            shown: "~/.claude/projects/-home-me-Projects-alpha/memory".to_owned(),
            notes: vec![
                Note {
                    kept: false,
                    key: "memory:alpha/MEMORY.md".to_owned(),
                    file: "MEMORY.md".to_owned(),
                    state: NoteState::New,
                },
                Note {
                    kept: false,
                    key: "memory:alpha/extra.md".to_owned(),
                    file: "extra.md".to_owned(),
                    state: NoteState::New,
                },
                Note {
                    kept: false,
                    key: "memory:alpha/changed.md".to_owned(),
                    file: "changed.md".to_owned(),
                    state: NoteState::Differs,
                },
            ],
            problem: None,
        });
        outside.stray_memory.push(StrayNotes {
            key: "-home-me-Projects-beta".to_owned(),
            folder: PathBuf::from("/home/me/.claude/projects/-home-me-Projects-beta/memory"),
            shown: "~/.claude/projects/-home-me-Projects-beta/memory".to_owned(),
            items: vec![outside::StrayNote {
                key: "memory:~/.claude/projects/-home-me-Projects-beta/memory/MEMORY.md".to_owned(),
                file: "MEMORY.md".to_owned(),
                shown: "~/.claude/projects/-home-me-Projects-beta/memory/MEMORY.md".to_owned(),
                slug: Slug::new("beta-memory").unwrap(),
                state: NoteState::New,
                kept: false,
                has_secret: false,
                blocked: None,
            }],
            notes: 1,
        });
        let snap = Snapshot {
            catalog: Arc::new(Catalog::default()),
            harnesses: Vec::new(),
            projects: Vec::new(),
            library: crate::library::Index::default(),
            outside,
            delivered: false,
            dismissed_flags: std::collections::BTreeSet::new(),
        };
        let mut pending = crate::proposal_review::PendingNotes::default();
        pending.insert(
            Some("alpha"),
            "MEMORY.md",
            "~/.claude/projects/-home-me-Projects-alpha/memory/MEMORY.md",
        );
        pending.insert(
            None,
            "MEMORY.md",
            "~/.claude/projects/-home-me-Projects-beta/memory/MEMORY.md",
        );

        let home = Path::new("/home/me");
        let view = memory_outside(&snap, &Scope::Global, home, &pending);
        assert_eq!(view.groups.len(), 1);
        let files: Vec<(&str, &str)> = view.groups[0]
            .rows
            .iter()
            .map(|r| (r.file.as_str(), r.label))
            .collect();
        // MEMORY.md is deduplicated; extra.md has empty label (no "Not in Mixtape" pill);
        // changed.md keeps its informative "Mixtape's copy differs" label.
        assert_eq!(
            files,
            [("extra.md", ""), ("changed.md", "Mixtape's copy differs")]
        );
        assert_eq!(view.importable, 1);
        assert!(view.stray.is_empty(), "beta's 1 stray note is pending");

        // Home's Found::of agrees with Outside Mixtape's count.
        let found = crate::home::Found::of(&snap, &pending);
        assert_eq!(found.notes, view.importable);
    }
}
