//! What the hub flags, for an agent: `list_review_items` names every item on Home's To
//! review, everything outside Mixtape on the hub's machine, machines' faults and MCP
//! servers set up twice, each with its fix; `bring_in` folds in the ones the hub can bring
//! in itself, by the ids the list gave (decision 0118).
//!
//! An agent names items only by id: what comes in is read again from the hub's own scan,
//! byte for byte, never from the agent. Non-hook items go through the same planners as
//! the owner's Bring in buttons (`import`, `subagent_ops`, `mcp::outside_input`,
//! `proposal_review::approve_as`) and commit as `Actor::Agent`; hub-local hooks (`hook:*`
//! and `hook-script:*`) are staged as non-executable `Kind::Hook` proposals for owner
//! passkey review (decision 0109) rather than committed live. An item whose text the
//! content scanner flags (for direct commits), or that holds a key, is left for the owner.

use std::collections::BTreeMap;

use mixtape_core::kernel::Scope;
use mixtape_fs::library::Tree;
use mixtape_fs::outside::NoteState;
use mixtape_fs::subagents::{self, OutsideAgent, State as DefState};
use serde::Deserialize;
use serde_json::{Value, json};

use crate::AppState;
use crate::change::{self, Actor, ChangeError, Outcome};
use crate::import::{self, Plan, Write};
use crate::views::{self, ClientMessage};

use super::ToolOutcome;

/// What fixes an item, as `fix` in the list.
const BRING_IN: &str = "bring_in";
/// The owner, on the hub's page `href`.
const OWNER: &str = "owner";
/// An agent or the owner on the machine named, by hand: `how` says what to do.
const ON_MACHINE: &str = "on_machine";
/// Another Mixtape tool, named in `how`.
const TOOL: &str = "tool";

/// The most ids one `bring_in` takes.
const MAX_IDS: usize = 200;

fn hub_url(s: &AppState) -> String {
    s.writer
        .as_ref()
        .map_or_else(String::new, |w| w.origin().to_owned())
}

fn item(id: Option<String>, kind: &str, title: String, fix: &str, how: String) -> Value {
    let mut m = serde_json::Map::new();
    m.insert("id".into(), id.map_or(Value::Null, Value::String));
    m.insert("kind".into(), Value::String(kind.to_owned()));
    m.insert("title".into(), Value::String(title));
    m.insert("fix".into(), Value::String(fix.to_owned()));
    m.insert("how".into(), Value::String(how));
    Value::Object(m)
}

/// `href` on the hub, as a full link when the hub knows its address.
fn link(s: &AppState, href: &str) -> String {
    format!("{}{href}", hub_url(s))
}

// ---------------------------------------------------------------- the list

/// Local servers outside Mixtape on the hub's machine, by name, with every copy found.
fn outside_servers(s: &AppState) -> BTreeMap<String, Vec<mixtape_fs::mcp::OutsideServer>> {
    let mut by_name: BTreeMap<String, Vec<_>> = BTreeMap::new();
    for o in mixtape_fs::mcp::scan_outside(&s.sources.home) {
        by_name.entry(o.found.name.clone()).or_default().push(o);
    }
    by_name
}

/// The names `mcp.toml` holds (local and gateway servers).
fn mixtape_servers(snap: &views::Snapshot) -> Vec<String> {
    snap.catalog
        .mcp_servers
        .iter()
        .map(|sv| sv.name.to_string())
        .chain(snap.catalog.mcp_gateway.iter().map(|g| g.name.to_string()))
        .collect()
}

/// How to take a hand-made copy of `name` out of `agent`'s own config, by hand.
fn remove_by_hand(agent: mixtape_core::kernel::HarnessKind, file: &str, name: &str) -> String {
    match agent {
        mixtape_core::kernel::HarnessKind::ClaudeCode => format!(
            "Run `claude mcp remove {name} -s user` (or remove `{name}` under `mcpServers` in {file}). Mixtape adds its own copy through its plugin, so Claude Code keeps the server."
        ),
        mixtape_core::kernel::HarnessKind::T3 => format!(
            "Remove `{name}` under `mcpServers` in {file}, keeping a backup of the file. Mixtape tracks its T3 Code entries in `~/.local/state/mixtape-client/t3-mcp.json` instead of adding inline markers to {file}, and will write its managed `{name}` entry on the next sync."
        ),
        mixtape_core::kernel::HarnessKind::ClaudeDesktop => format!(
            "Remove `{name}` under `mcpServers` in {file}, keeping a backup of the file. Mixtape tracks its Claude Desktop entries in `~/.local/state/mixtape-client/claude-desktop-mcp.json` instead of adding inline markers to {file}, and will write its managed `{name}` entry on the next sync."
        ),
        _ => format!(
            "Remove the `{name}` entry you added by hand in {file}, keeping a backup of the file. Leave entries Mixtape wrote (marked `mixtape`) alone; Mixtape keeps its own copy there."
        ),
    }
}

fn mcp_items(s: &AppState, snap: &views::Snapshot, hub: &str) -> Vec<Value> {
    let in_mixtape = mixtape_servers(snap);
    let mut out = Vec::new();
    for (name, copies) in outside_servers(s) {
        if in_mixtape.contains(&name) {
            for o in &copies {
                let mut v = item(
                    None,
                    "mcp-duplicate",
                    format!(
                        "{name} is in Mixtape and also set up by hand in {} on {hub}",
                        o.kind
                    ),
                    ON_MACHINE,
                    remove_by_hand(o.kind, &o.file, &name),
                );
                v["machine"] = json!(hub);
                v["agent"] = json!(o.kind.id());
                v["file"] = json!(o.file);
                out.push(v);
            }
            continue;
        }
        let found_in: Vec<String> = copies
            .iter()
            .map(|o| format!("{} ({})", o.kind, o.file))
            .collect();
        let title = format!(
            "MCP server {name} is outside Mixtape on {hub}, in {}",
            found_in.join(", ")
        );
        let first = &copies[0];
        let (fix, how) = if first.found.key_held {
            (
                OWNER,
                format!(
                    "Its config holds a key, so only the owner can import it into the hub's Secrets: {}",
                    link(
                        s,
                        &format!(
                            "/mcp/bring-in/key?{}",
                            form_urlencoded::Serializer::new(String::new())
                                .append_pair("agent", first.kind.id())
                                .append_pair("file", &first.file)
                                .append_pair("name", &name)
                                .finish()
                        )
                    )
                ),
            )
        } else {
            match server_input(s, &copies) {
                Ok(_) => (
                    BRING_IN,
                    "bring_in adds it to mcp.toml; every machine's agents get it. Then take the hand-made copies out (they show up as mcp-duplicate items).".to_owned(),
                ),
                Err(why) => (OWNER, why),
            }
        };
        let id = (fix == BRING_IN).then(|| format!("mcp:{name}"));
        let mut v = item(id, "mcp-outside", title, fix, how);
        v["machine"] = json!(hub);
        out.push(v);
    }
    // Machines that report a server of Mixtape's also set up by hand. The hub's own
    // machine was read above, file by file.
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    for c in clients.iter().filter(|c| c.machine != hub) {
        let Some(r) = &c.report else { continue };
        for h in &r.harnesses {
            for name in &h.mcp_by_hand {
                let file = mixtape_harness::mcp::OUTSIDE_FILES
                    .iter()
                    .find(|(k, _)| *k == h.kind)
                    .map_or_else(|| "its MCP config".to_owned(), |(_, f)| format!("~/{f}"));
                let mut v = item(
                    None,
                    "mcp-duplicate",
                    format!(
                        "{name} is in Mixtape and also set up by hand in {} on {}",
                        h.kind, c.machine
                    ),
                    ON_MACHINE,
                    remove_by_hand(h.kind, &file, name),
                );
                v["machine"] = json!(c.machine);
                v["agent"] = json!(h.kind.id());
                v["file"] = json!(file);
                out.push(v);
            }
        }
    }
    out
}

fn skill_items(s: &AppState, snap: &views::Snapshot, hub: &str) -> Vec<Value> {
    snap.outside
        .skills
        .iter()
        .filter(|i| import::actionable(i))
        .map(|i| {
            let title = format!("Skill {} is outside Mixtape on {hub}, at {}", i.name, i.shown_real);
            if import::plain_import(i) {
                item(
                    Some(format!("skill:{}", i.name)),
                    "skill-outside",
                    title,
                    BRING_IN,
                    "bring_in copies it into Global; mxtp links it into every agent on every machine.".to_owned(),
                )
            } else {
                let why = i.blocked().unwrap_or_else(|| {
                    "Mixtape has a skill of that name already; the owner compares the two".to_owned()
                });
                item(
                    None,
                    "skill-outside",
                    title,
                    OWNER,
                    format!("{why}: {}", link(s, "/skills#outside")),
                )
            }
        })
        .collect()
}

fn instruction_items(s: &AppState, snap: &views::Snapshot, hub: &str) -> Vec<Value> {
    let keep = &snap.catalog.placements.keep;
    mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, keep)
        .into_iter()
        .filter(|o| !o.kept && !o.already_in_global)
        .map(|o| {
            let title = format!(
                "{} instructions ({}) are outside Mixtape on {hub}",
                o.kind, o.shown
            );
            let href = link(s, "/instructions#outside");
            let (id, fix, how) = if o.has_secret {
                (
                    None,
                    OWNER,
                    format!(
                        "Holds what looks like a secret; secrets never go in git. Remove the secret first: {href}"
                    ),
                )
            } else if let Some(why) = &o.blocked {
                (None, OWNER, format!("{why}: {href}"))
            } else {
                match mixtape_fs::outside_instructions::read_own_text(&o, &s.sources.knowledge) {
                    Err(why) => (None, OWNER, format!("{why}: {href}")),
                    Ok(text) => match flag_in(&o.shown, &text) {
                        Some(why) => (
                            None,
                            OWNER,
                            format!("{why}, so only the owner can merge it on the hub: {href}"),
                        ),
                        None => (
                            Some(format!("instruction:{}", o.kind.id())),
                            BRING_IN,
                            "bring_in merges it into Global AGENTS.md so every agent on every machine reads it."
                                .to_owned(),
                        ),
                    },
                }
            };
            let mut v = item(id, "instruction-outside", title, fix, how);
            v["machine"] = json!(hub);
            v["agent"] = json!(o.kind.id());
            v["file"] = json!(o.shown);
            v
        })
        .collect()
}

fn note_items(s: &AppState, snap: &views::Snapshot, hub: &str) -> Vec<Value> {
    let pending = crate::proposal_review::pending_notes(s);
    let mut out = Vec::new();
    for group in &snap.outside.memory {
        for n in group.notes.iter().filter(|n| {
            !n.kept
                && n.state == NoteState::New
                && !pending.contains(group.project.as_str(), &n.file, &group.shown)
        }) {
            out.push(item(
                Some(format!("note:{}/{}", group.project, n.file)),
                "note-outside",
                format!(
                    "Claude Code note {} on {} is outside Mixtape on {hub}",
                    n.file, group.project
                ),
                BRING_IN,
                "bring_in copies it into the project's memory in Mixtape.".to_owned(),
            ));
        }
    }
    let href = link(s, "/memory#outside");
    for stray in &snap.outside.stray_memory {
        let label = import::stray_name(&stray.key, &s.sources.home);
        for n in stray.items.iter().filter(|n| {
            !n.kept && n.state != NoteState::Same && !pending.contains("", &n.file, &stray.shown)
        }) {
            let title = format!(
                "Claude Code note {} ({label}) is outside Mixtape on {hub}",
                n.file
            );
            let (id, fix, how) = if let Some(why) = &n.blocked {
                (None, OWNER, format!("{why}: {href}"))
            } else if n.state == NoteState::Differs {
                (
                    None,
                    OWNER,
                    format!(
                        "Mixtape already has Global memory/{}.md with different text; the owner compares them: {href}",
                        n.slug
                    ),
                )
            } else {
                match mixtape_fs::outside::read_stray_note(&s.sources.home, &stray.key, &n.file) {
                    Err(why) => (None, OWNER, format!("{why}: {href}")),
                    Ok(bytes) => match std::str::from_utf8(&bytes) {
                        Err(_) => (
                            None,
                            OWNER,
                            format!("Not valid UTF-8 text; review on the hub: {href}"),
                        ),
                        Ok(text) => match flag_in(&n.shown, text) {
                            Some(why) => (
                                None,
                                OWNER,
                                format!(
                                    "{why}, so only the owner can bring it in on the hub: {href}"
                                ),
                            ),
                            None => (
                                Some(format!("stray-note:{}/{}", stray.key, n.file)),
                                BRING_IN,
                                format!("bring_in copies it into Global memory/{}.md.", n.slug),
                            ),
                        },
                    },
                }
            };
            let mut v = item(id, "note-outside", title, fix, how);
            v["machine"] = json!(hub);
            v["file"] = json!(n.shown);
            out.push(v);
        }
    }
    out
}

fn hook_items(s: &AppState, snap: &views::Snapshot, hub: &str) -> Vec<Value> {
    let machine = s.this_machine();
    let mut out: Vec<Value> = snap
        .outside
        .hooks
        .iter()
        .filter(|h| !h.kept)
        .map(|h| {
            let title = format!(
                "Hook on {} in {} ({}) is outside Mixtape on {hub}",
                h.event, h.kind, h.config
            );
            match import::hook_blocked(h, &machine) {
                None => item(
                    Some(format!("hook:{}", h.name)),
                    "hook-outside",
                    title,
                    BRING_IN,
                    format!(
                        "bring_in stages hooks/{} (carrying the script it runs) as a non-executable hook proposal for owner passkey review at {}.",
                        h.name,
                        link(s, "/hooks#hook-proposals")
                    ),
                ),
                Some(why) => item(None, "hook-outside", title, OWNER, format!("{why}: {}", link(s, "/hooks"))),
            }
        })
        .collect();
    for r in crate::hook_repair::rows(&snap.outside, &machine) {
        let title = format!(
            "Hook {} runs {}, which is outside Mixtape, so machines without it skip the hook",
            r.name, r.script
        );
        let review_href = link(s, "/hooks#hook-proposals");
        out.push(match r.action {
            "script" => item(
                Some(format!("hook-script:{}", r.name)),
                "hook-runs-outside",
                title,
                BRING_IN,
                format!(
                    "bring_in stages a hook edit proposal copying the script into hooks/{} and updating run.sh for owner passkey review at {review_href}.",
                    r.name
                ),
            ),
            "machine" => item(
                Some(format!("hook-script:{}", r.name)),
                "hook-runs-outside",
                title,
                BRING_IN,
                format!(
                    "The script can't be brought in ({}); bring_in stages a hook edit proposal limiting hooks/{} to {hub} for owner passkey review at {review_href}.",
                    r.why, r.name
                ),
            ),
            _ => item(None, "hook-runs-outside", title, OWNER, r.why),
        });
    }
    out
}

fn subagent_items(s: &AppState, hub: &str) -> Vec<Value> {
    outside_defs(s)
        .into_iter()
        .filter(|o| !o.kept && o.state != DefState::Same)
        .map(|o| {
            let title = format!("Subagent {} is outside Mixtape on {hub}, at {}", o.name, o.shown);
            match &o.state {
                DefState::New => item(
                    Some(format!("subagent:{}", o.name)),
                    "subagent-outside",
                    title,
                    BRING_IN,
                    "bring_in copies it into Mixtape for every agent that has subagents.".to_owned(),
                ),
                DefState::Differs => item(
                    None,
                    "subagent-outside",
                    title,
                    OWNER,
                    format!(
                        "Mixtape has a subagent of that name with other text; the owner compares them: {}",
                        link(s, &format!("/subagents/{}", o.name))
                    ),
                ),
                DefState::Blocked(why) => item(None, "subagent-outside", title, OWNER, why.clone()),
                // Left out above: mxtp links Mixtape's copy in its place.
                DefState::Same => item(None, "subagent-outside", title, OWNER, String::new()),
            }
        })
        .collect()
}

fn outside_defs(s: &AppState) -> Vec<OutsideAgent> {
    let keep =
        mixtape_fs::library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep);
    subagents::outside(&s.sources.home, &s.sources.knowledge, &keep)
}

fn proposal_items(s: &AppState) -> Vec<Value> {
    crate::proposal_review::listed(s)
        .into_iter()
        .map(|p| {
            let id = p["id"].as_str().unwrap_or_default().to_owned();
            let kind = p["kind"].as_str().unwrap_or("item");
            let is_hook = kind == "hook";
            let is_skill = kind == "skill";
            let is_subagent = kind == "subagent";
            let is_edit = kind == "edit";
            let has_scripts = p["has_scripts"].as_bool().unwrap_or(false);
            let replaces = p["replaces"].as_bool().unwrap_or(false);
            let flagged = p["flags"].as_array().is_some_and(|f| !f.is_empty());
            let blocked = p["blocked"].as_str().filter(|b| !b.is_empty());
            let title = format!(
                "{kind} {} from {}, waiting to come into Mixtape",
                p["title"].as_str().unwrap_or_default(),
                p["machine"].as_str().unwrap_or("a machine"),
            );
            let review_href = if is_skill {
                link(s, "/skills#skill-proposals")
            } else {
                link(s, "/")
            };
            let mut v = match (
                blocked,
                is_hook,
                is_subagent,
                is_skill && has_scripts,
                is_edit || replaces,
                flagged,
            ) {
                (Some(why), _, _, _, _, _) => item(None, "proposal", title, OWNER, why.to_owned()),
                (None, true, _, _, _, _) => item(
                    None,
                    "proposal",
                    title,
                    OWNER,
                    format!(
                        "Hook proposals run executable scripts on paired machines and require owner passkey approval on the hub: {}",
                        link(s, "/hooks#hook-proposals")
                    ),
                ),
                (None, false, true, _, _, _) => item(
                    None,
                    "proposal",
                    title,
                    OWNER,
                    format!(
                        "Subagent proposals require owner review on the hub before importing: {}",
                        link(s, "/subagents#subagent-proposals")
                    ),
                ),
                (None, false, false, true, _, _) => item(
                    None,
                    "proposal",
                    title,
                    OWNER,
                    format!(
                        "Skill proposals with scripts or executable files require owner passkey review on the hub: {review_href}"
                    ),
                ),
                (None, false, false, false, true, _) => item(
                    None,
                    "proposal",
                    title,
                    OWNER,
                    format!(
                        "It replaces an existing item in Mixtape, so only the owner can approve it on the hub: {review_href}"
                    ),
                ),
                (None, false, false, false, false, true) => item(
                    None,
                    "proposal",
                    title,
                    OWNER,
                    format!(
                        "The content scanner flags it, so only the owner can bring it in: {review_href}"
                    ),
                ),
                (None, false, false, false, false, false) => item(
                    Some(format!("proposal:{id}")),
                    "proposal",
                    title,
                    BRING_IN,
                    if kind == "instruction" {
                        "bring_in merges it into Global AGENTS.md.".to_owned()
                    } else {
                        "bring_in brings it into Mixtape.".to_owned()
                    },
                ),
            };
            v["machine"] = p["machine"].clone();
            v
        })
        .collect()
}

fn problem_items(s: &AppState, snap: &views::Snapshot) -> Vec<Value> {
    let paired = s.paired_machines();
    let this_machine = s.this_machine();
    let clients = s
        .writer
        .as_ref()
        .map_or_else(Vec::new, |w| w.clients.list());
    let pending = crate::proposal_review::pending_notes(s);
    let overview = views::overview(
        snap,
        &paired,
        &this_machine,
        false,
        &s.hub,
        &clients,
        &crate::proposal_review::returning(s),
        &pending,
    );
    let mut out: Vec<Value> = overview
        .flagged
        .iter()
        .map(|f| {
            let mut v = item(
                None,
                "content-flag",
                format!("{} {}: {}", f.what, f.name, f.summary),
                OWNER,
                format!(
                    "The content scanner flagged this item. Review it on the hub to edit it or dismiss a false positive (owner-only): {}",
                    link(s, &f.href)
                ),
            );
            v["item_kind"] = json!(f.what);
            v["name"] = json!(f.name);
            v["summary"] = json!(f.summary);
            v["href"] = json!(f.href);
            v
        })
        .collect();
    out.extend(overview.problems.iter().map(|p| {
        let mut v = item(
            None,
            "store-problem",
            p.message.clone(),
            TOOL,
            format!(
                "Fix it at {} with the skill, instruction or memory tools (or ask the owner to on the hub).",
                p.path
            ),
        );
        v["path"] = json!(p.path);
        v
    }));
    out.extend(
        overview
            .notices
            .iter()
            .map(|n| item(None, "notice", n.text.clone(), OWNER, link(s, &n.href))),
    );
    for c in &clients {
        let Some(r) = &c.report else { continue };
        for line in views::reported_lines(r) {
            if line.message != ClientMessage::Fault {
                continue;
            }
            let mut v = item(
                None,
                "machine-fault",
                line.text.to_owned(),
                ON_MACHINE,
                format!(
                    "On {}: run `mxtp status` and fix what it names; `mxtp sync` tries again.",
                    c.machine
                ),
            );
            v["machine"] = json!(c.machine);
            out.push(v);
        }
    }
    out
}

fn tidy_items(s: &AppState, snap: &views::Snapshot) -> Vec<Value> {
    let o = &snap.outside;
    let href = link(s, "/skills/tidy");
    let mut out = Vec::new();
    for d in &o.duplicates {
        out.push(item(
            None,
            "skill-in-two-places",
            format!(
                "Project {} has its own {} skill, and Mixtape has a Global one of that name{}",
                d.project,
                d.name,
                if d.same { " with the same files" } else { "" }
            ),
            OWNER,
            format!("Keep one with Tidy up ({href}), or delete one with delete_skill."),
        ));
    }
    for c in &o.claude_only {
        out.push(item(
            None,
            "skill-claude-only",
            format!(
                "Project {}'s skill {} is in .claude/skills, which only Claude-style agents read",
                c.project, c.name
            ),
            OWNER,
            format!("Tidy up moves it to .agents/skills: {href}"),
        ));
    }
    out
}

/// `list_review_items`: every item the hub flags, with its fix.
pub(crate) async fn list_review_items(s: &AppState) -> ToolOutcome {
    let Ok(snap) = s.snapshot().await else {
        return ToolOutcome::err("store unreadable", "Couldn't read the store.");
    };
    let hub = s.hub.to_string();
    let mut items = Vec::new();
    items.extend(mcp_items(s, &snap, &hub));
    items.extend(skill_items(s, &snap, &hub));
    items.extend(hook_items(s, &snap, &hub));
    items.extend(instruction_items(s, &snap, &hub));
    items.extend(note_items(s, &snap, &hub));
    items.extend(subagent_items(s, &hub));
    items.extend(proposal_items(s));
    items.extend(problem_items(s, &snap));
    items.extend(tidy_items(s, &snap));
    let can_bring_in = items.iter().filter(|v| v["fix"] == BRING_IN).count();
    ToolOutcome::ok(json!({
        "hub": hub,
        "count": items.len(),
        "can_bring_in": can_bring_in,
        "items": items,
        "next_step": if can_bring_in > 0 {
            "Call bring_in with the ids you want (or all: true) to fold them in. Fix on_machine items on the machine named, and pass owner items to the owner with their link."
        } else {
            "Nothing here can be brought in by an agent; fix on_machine items on the machine named, and pass owner items to the owner with their link."
        },
    }))
}

// ---------------------------------------------------------------- bring_in

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct BringInArgs {
    #[serde(default)]
    ids: Vec<String>,
    #[serde(default)]
    all: bool,
}

/// The first line of `text` the content scanner flags, or a key-shaped line, in words.
fn flag_in(label: &str, text: &str) -> Option<String> {
    if let Some(line) = mixtape_core::catalog::secret::secret_line(text) {
        return Some(format!("{label} line {line} looks like a secret"));
    }
    mixtape_core::scan::scan(text, mixtape_core::scan::Format::of(label))
        .first()
        .map(|f| format!("{label} line {}: {}", f.line, f.label))
}

fn flag_in_tree(base: &str, tree: &Tree) -> Option<String> {
    tree.files.iter().find_map(|f| {
        let text = std::str::from_utf8(&f.bytes).ok()?;
        flag_in(&format!("{base}/{}", f.rel.display()), text)
    })
}

/// Whether anything a plan writes is flagged, so an agent leaves it for the owner.
fn flag_in_plan(plan: &Plan) -> Option<String> {
    plan.writes.iter().find_map(|w| match w {
        Write::Tree { rel, tree, .. } => flag_in_tree(rel, tree),
        Write::File { rel, bytes } | Write::FileMode { rel, bytes, .. } => {
            flag_in(rel, std::str::from_utf8(bytes).ok()?)
        }
        Write::AppendInstruction { source_label, text } => flag_in(source_label, text),
        _ => None,
    })
}

/// The one input every copy of an outside server agrees on.
fn server_input(
    s: &AppState,
    copies: &[mixtape_fs::mcp::OutsideServer],
) -> Result<mixtape_fs::mcp::ServerInput, String> {
    let mut inputs = copies.iter().map(|o| crate::mcp::outside_input(s, o));
    let first = inputs.next().ok_or_else(|| "It is gone.".to_owned())??;
    for next in inputs {
        let next = next?;
        if next.command != first.command || next.args != first.args || next.env != first.env {
            return Err(
                "Its copies in different agents differ, so the owner picks one on the hub's MCP page."
                    .to_owned(),
            );
        }
    }
    Ok(first)
}

/// One planned item: the knowledge-repo plan it adds to, or a change of its own.
enum Planned {
    Knowledge(Plan),
    HookProposal(crate::hook_ops::PreparedHookProposal),
    Subagent(OutsideAgent),
    Server(String, mixtape_fs::mcp::ServerInput),
    Proposal(String),
}

fn first_tree(plan: &Plan) -> Option<&Tree> {
    plan.writes.iter().find_map(|w| match w {
        Write::Tree { tree, .. } => Some(tree),
        _ => None,
    })
}

fn plan_hook_script(
    s: &AppState,
    snap: &views::Snapshot,
    rest: &str,
    gone: impl Fn() -> String,
) -> Result<Planned, String> {
    let machine = s.this_machine();
    let row = crate::hook_repair::rows(&snap.outside, &machine)
        .into_iter()
        .find(|r| r.name == rest)
        .ok_or_else(&gone)?;
    let k = &s.sources.knowledge;
    let plan = match row.action {
        "script" => {
            crate::hook_repair::plan_bring_script(k, &snap.outside, &snap.catalog, rest, &machine)?
        }
        "machine" => {
            crate::hook_repair::plan_this_machine(k, &snap.outside, &snap.catalog, rest, &machine)?
        }
        _ => return Err(row.why),
    };
    let tree = first_tree(&plan).ok_or_else(&gone)?;
    let slug = mixtape_core::kernel::Slug::new(rest).map_err(|_| gone())?;
    let loaded = mixtape_fs::hook_files::read(k, &slug)?;
    let found = if row.action == "machine" {
        format!(
            "Limit hooks/{rest} to {} only (runs {} outside Mixtape)",
            machine.as_deref().unwrap_or(&s.hub),
            row.script
        )
    } else {
        format!("Bring {} into hooks/{rest} on {}", row.script, s.hub)
    };
    let prepared =
        crate::hook_ops::prepare_brought_hook_proposal(slug, Some(loaded.base), &found, tree)
            .map_err(|(_, msg)| msg)?;
    Ok(Planned::HookProposal(prepared))
}

/// Plans item `id` against a fresh scan, or says why it stays.
#[allow(clippy::too_many_lines)]
fn plan_item(
    s: &AppState,
    snap: &views::Snapshot,
    servers: &BTreeMap<String, Vec<mixtape_fs::mcp::OutsideServer>>,
    defs: &[OutsideAgent],
    id: &str,
) -> Result<Planned, String> {
    let (kind, rest) = id
        .split_once(':')
        .ok_or_else(|| format!("{id} isn't an id list_review_items gave."))?;
    let gone = || format!("{id} isn't outside Mixtape any more, or can't come in plainly.");
    let knowledge = |p: Option<Plan>| -> Result<Planned, String> {
        let plan = p.ok_or_else(gone)?;
        match flag_in_plan(&plan) {
            Some(why) => Err(format!(
                "{why}, so an agent can't bring it in; the owner can on the hub."
            )),
            None => Ok(Planned::Knowledge(plan)),
        }
    };
    match kind {
        "skill" => knowledge(import::plan_bring_skills(s, snap, Some(rest))?.map(|(p, _)| p)),
        "instruction" => {
            let keep = &snap.catalog.placements.keep;
            let found =
                mixtape_fs::outside_instructions::scan(&s.sources.home, &s.sources.knowledge, keep)
                    .into_iter()
                    .find(|o| {
                        !o.kept
                            && !o.already_in_global
                            && o.blocked.is_none()
                            && !o.has_secret
                            && (o.kind.id() == rest || o.key == rest)
                    })
                    .ok_or_else(gone)?;
            let text =
                mixtape_fs::outside_instructions::read_own_text(&found, &s.sources.knowledge)?;
            let plan = import::knowledge(
                s,
                vec![Write::AppendInstruction {
                    source_label: found.shown,
                    text,
                }],
                format!("Merge {}'s instructions into Global AGENTS.md", found.kind),
            );
            knowledge(Some(plan))
        }
        "note" => knowledge(import::plan_bring_notes(
            s,
            snap,
            &Scope::Global,
            Some(rest),
        )?),
        "stray-note" => {
            let (folder_key, file) = rest.split_once('/').ok_or_else(gone)?;
            let (group, note) = snap
                .outside
                .stray_memory
                .iter()
                .find_map(|g| {
                    if g.key != folder_key {
                        return None;
                    }
                    g.items
                        .iter()
                        .find(|n| {
                            n.file == file
                                && !n.kept
                                && n.blocked.is_none()
                                && n.state == NoteState::New
                        })
                        .map(|n| (g, n))
                })
                .ok_or_else(gone)?;
            let rel = format!("memory/{}.md", note.slug);
            if std::fs::symlink_metadata(s.sources.knowledge.join(&rel)).is_ok() {
                return Err(format!(
                    "Mixtape already has Global {rel}; the owner compares them on the hub."
                ));
            }
            let bytes =
                mixtape_fs::outside::read_stray_note(&s.sources.home, &group.key, &note.file)?;
            if std::str::from_utf8(&bytes).is_err() {
                return Err("That note isn't valid UTF-8 text.".to_owned());
            }
            let label = import::stray_name(&group.key, &s.sources.home);
            let plan = import::knowledge(
                s,
                vec![Write::File { rel, bytes }],
                format!(
                    "Bring Claude Code's note {} ({label}) into Global memory",
                    note.file
                ),
            );
            knowledge(Some(plan))
        }
        "hook" => {
            let machine = s.this_machine();
            let outside_hook = snap
                .outside
                .hooks
                .iter()
                .find(|h| !h.kept && import::hook_blocked(h, &machine).is_none() && h.name == rest)
                .ok_or_else(gone)?;
            let plan = import::plan_bring_hooks(s, snap, Some(rest), false)?.ok_or_else(gone)?;
            let tree = first_tree(&plan).ok_or_else(gone)?;
            let slug = mixtape_core::kernel::Slug::new(rest).map_err(|_| gone())?;
            let found = format!(
                "{} · {} in {}",
                outside_hook.kind, outside_hook.event, outside_hook.config
            );
            let prepared = crate::hook_ops::prepare_brought_hook_proposal(slug, None, &found, tree)
                .map_err(|(_, msg)| msg)?;
            Ok(Planned::HookProposal(prepared))
        }
        "hook-script" => plan_hook_script(s, snap, rest, gone),
        "subagent" => {
            let item = defs
                .iter()
                .find(|o| o.name == rest && !o.kept && o.state == DefState::New)
                .ok_or_else(gone)?;
            let text = subagents::outside_text(item)?;
            if let Some(why) = flag_in(&item.shown, &text) {
                return Err(format!(
                    "{why}, so an agent can't bring it in; the owner can on the hub."
                ));
            }
            Ok(Planned::Subagent(item.clone()))
        }
        "mcp" => {
            if mixtape_servers(snap).iter().any(|n| n == rest) {
                return Err(format!("{rest} is in Mixtape already."));
            }
            let copies = servers.get(rest).ok_or_else(gone)?;
            Ok(Planned::Server(rest.to_owned(), server_input(s, copies)?))
        }
        "proposal" => Ok(Planned::Proposal(rest.to_owned())),
        _ => Err(format!("{id} isn't an id list_review_items gave.")),
    }
}

/// Every id `list_review_items` would offer to bring in now.
async fn every_id(s: &AppState) -> Vec<String> {
    match list_review_items(s).await {
        ToolOutcome::Ok(v) => v["items"]
            .as_array()
            .into_iter()
            .flatten()
            .filter(|i| i["fix"] == BRING_IN)
            .filter_map(|i| i["id"].as_str().map(str::to_owned))
            .collect(),
        _ => Vec::new(),
    }
}

fn sha_of(o: &Outcome) -> Option<String> {
    match o {
        Outcome::Committed { sha, .. } => Some(sha.clone()),
        Outcome::Unchanged => None,
    }
}

fn refusal(e: ChangeError) -> String {
    super::write::change_refusal(e).message
}

/// What one `bring_in` did, item by item.
#[derive(Default)]
struct Tally {
    brought: Vec<String>,
    staged: Vec<Value>,
    left: Vec<Value>,
    commits: Vec<String>,
}

impl Tally {
    fn leave(&mut self, id: &str, why: &str) {
        self.left.push(json!({ "id": id, "why": why }));
    }

    /// Records one commit's outcome for the items it carried.
    fn record(&mut self, ids: Vec<String>, outcome: Result<Outcome, ChangeError>) {
        match outcome {
            Ok(o) => {
                self.commits.extend(sha_of(&o));
                self.brought.extend(ids);
            }
            Err(e) => {
                let why = refusal(e);
                for id in &ids {
                    self.leave(id, &why);
                }
            }
        }
    }
}

/// The ids an agent asked for, checked.
async fn asked_ids(s: &AppState, args: Value) -> Result<Vec<String>, ToolOutcome> {
    let args: BringInArgs = serde_json::from_value(args)
        .map_err(|e| ToolOutcome::err("invalid arguments", format!("Invalid arguments: {e}")))?;
    let ids = if args.all {
        every_id(s).await
    } else {
        args.ids
    };
    if ids.is_empty() {
        return Err(ToolOutcome::err(
            "invalid arguments",
            "Name ids from list_review_items, or pass all: true.",
        ));
    }
    if ids.len() > MAX_IDS {
        return Err(ToolOutcome::err(
            "invalid arguments",
            format!("At most {MAX_IDS} ids at once."),
        ));
    }
    Ok(ids)
}

/// The knowledge repo's files from every item that writes there, as one commit.
async fn commit_knowledge(
    s: &AppState,
    actor: Actor<'_>,
    items: Vec<(String, Plan)>,
    t: &mut Tally,
) {
    let mut writes: Vec<Write> = Vec::new();
    let mut ids = Vec::new();
    for (id, plan) in items {
        if plan.writes.iter().any(|w| {
            writes.iter().any(|x| {
                x.rel() == w.rel()
                    && !matches!(
                        (x, w),
                        (
                            Write::AppendInstruction { .. },
                            Write::AppendInstruction { .. }
                        )
                    )
            })
        }) {
            t.leave(
                &id,
                "Another item in this call writes the same place; bring it in on its own.",
            );
            continue;
        }
        writes.extend(plan.writes);
        ids.push(id);
    }
    if writes.is_empty() {
        return;
    }
    let plan = Plan {
        kind: mixtape_core::catalog::edit::RepoKind::Knowledge,
        root: s.sources.knowledge.clone(),
        writes,
        message: format!(
            "Bring {} into Mixtape",
            crate::views::plural(
                ids.len(),
                "item from this machine",
                "items from this machine"
            )
        ),
    };
    let (repos, apply) = import::to_change(vec![plan]);
    t.record(ids, change::commit_as(s, actor, repos, apply).await);
}

/// Every server into `mcp.toml`, as one commit.
async fn commit_servers(
    s: &AppState,
    actor: Actor<'_>,
    items: Vec<(String, String, mixtape_fs::mcp::ServerInput)>,
    t: &mut Tally,
) {
    if items.is_empty() {
        return;
    }
    let names: Vec<String> = items.iter().map(|(_, n, _)| n.clone()).collect();
    let (ids, adds): (Vec<String>, Vec<_>) = items
        .into_iter()
        .map(|(id, n, input)| (id, (n, input)))
        .unzip();
    let (_, base) = crate::mcp::current(s);
    let outcome = crate::mcp::change_file(
        s,
        actor,
        &base,
        format!(
            "Bring the MCP server{} {} into Mixtape",
            if names.len() == 1 { "" } else { "s" },
            names.join(", ")
        ),
        Box::new(move |text| {
            let mut text = text.to_owned();
            for (name, input) in &adds {
                text = mixtape_fs::mcp::set_server(&text, None, name, input).map_err(|e| e.0)?;
            }
            Ok(text)
        }),
    )
    .await;
    t.record(ids, outcome);
}

fn answer(s: &AppState, t: &Tally) -> ToolOutcome {
    let reach = super::Reach::of(s);
    let syncing = !t.commits.is_empty() && reach.sends(s);
    let review_url = link(s, "/hooks#hook-proposals");
    let again = "Run list_review_items again: a brought-in MCP server's hand-made copies now show as mcp-duplicate items to remove on each machine.";
    let next_step = match (t.brought.is_empty(), t.staged.is_empty()) {
        (true, true) => "Nothing came in; `left` says why for each.".to_owned(),
        (true, false) => format!(
            "Staged {} for owner passkey review — not committed, executable, or synced yet. Ask the owner to inspect and approve at {review_url}.",
            crate::views::plural(t.staged.len(), "hook proposal", "hook proposals")
        ),
        (false, true) => match reach.waiting(&hub_url(s)) {
            None => format!(
                "Committed on the hub; background sync sends it to the owner's machines. {again}"
            ),
            Some(why) => format!("Committed on the hub. {why} {again}"),
        },
        (false, false) => {
            let committed = match reach.waiting(&hub_url(s)) {
                None => {
                    "Non-hook items committed on the hub and syncing in the background.".to_owned()
                }
                Some(why) => why,
            };
            format!(
                "{committed} Staged {} for owner passkey review at {review_url} — hooks are not committed, executable, or synced until approved.",
                crate::views::plural(t.staged.len(), "hook proposal", "hook proposals")
            )
        }
    };
    let mut payload = json!({
        "brought_in": t.brought,
        "staged_proposals": t.staged,
        "left": t.left,
        "commits": t.commits,
        "syncing": syncing,
        "next_step": next_step,
    });
    if !t.staged.is_empty() {
        payload["status"] = json!("pending_owner_review");
        payload["review_url"] = json!(review_url);
    }
    ToolOutcome::ok(payload)
}

/// `bring_in`: folds the named items (or every one that can come in) into Mixtape as an
/// agent, in as few commits as it can: one for the knowledge repo's files, one for
/// `mcp.toml`, one per subagent and per machine's proposal.
pub(crate) async fn bring_in(s: &AppState, machine: &str, args: Value) -> ToolOutcome {
    let actor = Actor::Agent { machine };
    if let Err(e) = actor.authorise(s) {
        return ToolOutcome::err("refused", refusal(e));
    }
    let ids = match asked_ids(s, args).await {
        Ok(ids) => ids,
        Err(refused) => return refused,
    };
    let Ok(snap) = import::fresh(s).await else {
        return ToolOutcome::err("store unreadable", "Couldn't read the store.");
    };
    let servers = outside_servers(s);
    let defs = outside_defs(s);

    let mut t = Tally::default();
    let (mut knowledge, mut adds, mut rest) = (Vec::new(), Vec::new(), Vec::new());
    let mut seen = std::collections::BTreeSet::new();
    for id in ids {
        if !seen.insert(id.clone()) {
            continue;
        }
        match plan_item(s, &snap, &servers, &defs, &id) {
            Err(why) => t.leave(&id, &why),
            Ok(Planned::Knowledge(plan)) => knowledge.push((id, plan)),
            Ok(Planned::Server(name, input)) => adds.push((id, name, input)),
            Ok(other) => rest.push((id, other)),
        }
    }
    commit_knowledge(s, actor, knowledge, &mut t).await;
    commit_servers(s, actor, adds, &mut t).await;
    for (id, p) in rest {
        match p {
            Planned::HookProposal(prepared) => {
                match crate::hook_ops::stage_prepared_hook_proposal(s, machine, prepared).await {
                    Ok(mut staged) => {
                        staged["id"] = json!(id);
                        t.staged.push(staged);
                    }
                    Err((_, why)) => t.leave(&id, &why),
                }
            }
            Planned::Subagent(item) => {
                let outcome =
                    match crate::subagent_ops::plan_bring_in(&s.sources.knowledge, &item, false) {
                        Ok(Some((repos, apply))) => change::commit_as(s, actor, repos, apply).await,
                        Ok(None) => Ok(Outcome::Unchanged),
                        Err(why) => Err(ChangeError::Refused(why)),
                    };
                t.record(vec![id], outcome);
            }
            Planned::Proposal(pid) => {
                let outcome = crate::proposal_review::approve_as(s, actor, &pid).await;
                t.record(vec![id], outcome);
            }
            Planned::Knowledge(_) | Planned::Server(..) => {}
        }
    }
    answer(s, &t)
}

#[cfg(test)]
mod tests {
    use mixtape_core::kernel::HarnessKind;

    use super::remove_by_hand;

    #[test]
    fn t3_duplicate_mcp_guidance_mentions_t3_record_and_not_inline_markers() {
        let how = remove_by_hand(HarnessKind::T3, "~/.t3/userdata/settings.json", "notes");
        assert!(how.contains("`notes`"), "{how}");
        assert!(how.contains("`mcpServers`"), "{how}");
        assert!(how.contains("~/.t3/userdata/settings.json"), "{how}");
        assert!(how.contains("t3-mcp.json"), "{how}");
        assert!(!how.contains("marked `mixtape`"), "{how}");
        assert!(!how.contains("Leave entries Mixtape wrote"), "{how}");
    }

    #[test]
    fn non_t3_duplicate_mcp_guidance_is_unchanged() {
        let claude = remove_by_hand(HarnessKind::ClaudeCode, "~/.claude.json", "notes");
        assert!(
            claude.contains("claude mcp remove notes -s user"),
            "{claude}"
        );

        let opencode = remove_by_hand(
            HarnessKind::OpenCode,
            "~/.config/opencode/opencode.json",
            "notes",
        );
        assert!(
            opencode.contains("Leave entries Mixtape wrote (marked `mixtape`) alone"),
            "{opencode}"
        );
    }
}
