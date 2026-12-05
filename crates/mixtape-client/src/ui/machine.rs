//! The "This machine" page: each agent and what it gets from Mixtape, what was found here
//! outside Mixtape, the last update and what it changed, and (loaded after the page, since
//! it asks the hub) what the next one would change.

use askama::Template;
use axum::extract::State;
use axum::response::{Html, IntoResponse, Response};
use mixtape_core::catalog::DefKind;
use mixtape_core::distribution::HarnessReport;
use mixtape_fs::Sources;
use mixtape_fs::outside::{HookOwner, NoteState};

use super::icons;
use super::page::Frame;
use super::{Ui, when};
use crate::config::{Config, Paths, State as Trust};
use crate::last::LastUpdate;
use crate::pass::{self, Fetched};
use crate::plan::McpNotes;
use crate::preview::{self, sentence};
use crate::{http, release, report};

/// One agent set up for this login.
#[derive(Clone, Debug)]
pub(crate) struct Agent {
    pub icon: &'static str,
    pub name: String,
    pub skills: String,
    /// Broken links and skills outside Mixtape, in problem red.
    pub flag: String,
    pub instructions: String,
    pub instructions_ok: bool,
    pub extras: String,
    /// The folders it reads skills from, as `~/...`.
    pub dirs: Vec<String>,
}

/// One thing found here that isn't in Mixtape.
#[derive(Clone, Debug)]
pub(crate) struct Found {
    pub kind: &'static str,
    pub name: String,
    pub detail: String,
    /// What the page names it by, to bring it in: the outside scan's key.
    pub key: String,
    /// Why it can't be brought in, when it can't.
    pub blocked: Option<String>,
}

/// The last run that changed something.
#[derive(Clone, Debug)]
pub(crate) struct Last {
    pub title: String,
    pub summary: Vec<String>,
    pub lines: Vec<String>,
    pub problems: Vec<String>,
}

#[derive(Template)]
#[template(path = "ui/machine.html")]
pub(crate) struct MachinePage {
    pub page: Frame,
    /// Set when this login isn't paired: the page says only that.
    pub unpaired: Option<String>,
    pub agents: Vec<Agent>,
    /// Agents Mixtape knows that aren't set up here.
    pub absent: Vec<String>,
    pub found: Vec<Found>,
    pub last: Option<Last>,
    /// "This machine has update 7."
    pub applied: String,
}

#[derive(Template)]
#[template(path = "ui/next.html")]
pub(crate) struct NextPart {
    pub title: String,
    pub lines: Vec<String>,
    pub problems: Vec<String>,
}

fn plural(n: u32, one: &str, many: &str) -> String {
    crate::pass::plural(n as usize, one, many)
}

fn agent(h: &HarnessReport, dirs: Vec<String>) -> Agent {
    let mut flags = Vec::new();
    if h.skills_outside > 0 {
        flags.push(format!("{} outside Mixtape", h.skills_outside));
    }
    if h.broken > 0 {
        flags.push(plural(h.broken, "broken link", "broken links"));
    }
    let (instructions, instructions_ok) = match h.instructions.as_str() {
        "linked" => ("Global instructions linked", true),
        "imports" => ("Global instructions imported", true),
        "separate" => ("Its own instructions file", false),
        _ => ("No global instructions", false),
    };
    let extras = [
        (h.hooks_managed, "hook", "hooks"),
        (h.agents_from_mixtape, "subagent", "subagents"),
        (h.mcp_from_mixtape, "MCP server", "MCP servers"),
    ]
    .into_iter()
    .filter(|(n, ..)| *n > 0)
    .map(|(n, one, many)| plural(n, one, many))
    .collect::<Vec<_>>()
    .join(" · ");
    Agent {
        icon: icons::icon(h.kind),
        name: h.kind.to_string(),
        skills: plural(
            h.skills_from_mixtape,
            "skill from Mixtape",
            "skills from Mixtape",
        ),
        flag: flags.join(", "),
        instructions: instructions.to_owned(),
        instructions_ok,
        extras,
        dirs,
    }
}

/// What was found here outside Mixtape that the owner could bring in.
fn found(sources: &Sources) -> Vec<Found> {
    let (out, _) = crate::bring::look(sources);
    let mut rows = Vec::new();
    for s in out.skills.iter().filter(|s| s.actionable()) {
        rows.push(Found {
            kind: "Skill",
            name: s.name.clone(),
            detail: s.entries.join(", "),
            key: s.key.clone(),
            blocked: None,
        });
    }
    for d in out
        .defs
        .iter()
        .filter(|d| !d.kept && d.clash.as_ref().is_none_or(|c| !c.same))
    {
        let (kind, blocked) = match d.kind {
            DefKind::Agent => ("Subagent", d.blocked()),
            DefKind::Command => (
                "Command",
                d.blocked()
                    .or_else(|| Some("Slash commands come in from the hub once ready".to_owned())),
            ),
        };
        rows.push(Found {
            kind,
            name: d.name.clone(),
            detail: d.entries.join(", "),
            key: d.key.clone(),
            blocked,
        });
    }
    for h in out
        .hooks
        .iter()
        .filter(|h| h.owner == HookOwner::Owner && !h.kept)
    {
        let matcher = h
            .matcher
            .as_ref()
            .map_or_else(String::new, |m| format!(" · {m}"));
        rows.push(Found {
            kind: "Hook",
            name: h.name.clone(),
            detail: format!("{} · {}{matcher} · {}", h.kind, h.event, h.config),
            key: h.key.clone(),
            blocked: h.blocked(),
        });
    }
    for p in &out.memory {
        let new = p
            .notes
            .iter()
            .filter(|n| !n.kept && n.state != NoteState::Same)
            .count();
        if new > 0 {
            rows.push(Found {
                kind: "Notes",
                name: p.project.to_string(),
                detail: format!("{new} notes in {}", p.shown),
                key: String::new(),
                blocked: Some("Notes come in from the hub's Memory page for now".to_owned()),
            });
        }
    }
    rows
}

fn last(paths: &Paths, now: u64) -> Option<Last> {
    let l = LastUpdate::load(&paths.last_update)?;
    Some(Last {
        title: format!("Update {} · {}", l.number, when(l.at, now)),
        summary: l.summary,
        lines: l.lines,
        problems: l.problems,
    })
}

fn gather(ui: &Ui) -> MachinePage {
    let paths = &ui.paths;
    let mut page = Frame::new(ui, "machine", "This machine");
    let config = match Config::load(&paths.config) {
        Ok(c) => c,
        Err(e) => {
            return MachinePage {
                page,
                unpaired: Some(sentence(&e)),
                agents: Vec::new(),
                absent: Vec::new(),
                found: Vec::new(),
                last: None,
                applied: String::new(),
            };
        }
    };
    page.set_machine(&config);
    let trust = Trust::load(&paths.state).unwrap_or_default();
    let sources = crate::bring::local_sources(paths);
    let views = mixtape_fs::scan_harnesses(&sources);
    let reports = report::harnesses(&paths.home, &paths.sources, &McpNotes::default());
    let mut agents = Vec::new();
    let mut absent = Vec::new();
    for (h, v) in reports.iter().zip(&views) {
        if h.kind.is_host() {
            continue;
        }
        if h.present {
            let dirs = v
                .skill_dirs
                .iter()
                .filter(|d| d.exists)
                .map(|d| d.path.clone())
                .collect();
            agents.push(agent(h, dirs));
        } else {
            absent.push(h.kind.to_string());
        }
    }
    let found = found(&sources);
    page.totals = format!(
        "{} · {} outside Mixtape",
        plural(
            u32::try_from(agents.len()).unwrap_or(u32::MAX),
            "agent",
            "agents"
        ),
        found.len()
    );
    let applied = trust.last_applied.map_or_else(
        || "This machine hasn't applied an update yet.".to_owned(),
        |n| format!("This machine has update {n}."),
    );
    MachinePage {
        page,
        unpaired: None,
        agents,
        absent,
        found,
        last: last(paths, super::Clock::now()),
        applied,
    }
}

pub(crate) async fn page(State(ui): State<Ui>) -> Response {
    let page = tokio::task::spawn_blocking(move || gather(&ui)).await;
    match page.map(|p| p.render()) {
        Ok(Ok(html)) => Html(html).into_response(),
        _ => super::failed(),
    }
}

/// The dry run of what the hub has, in words: what mixtaped would change here now.
fn next_part(ui: &Ui) -> NextPart {
    let paths = &ui.paths;
    let (Ok(config), Ok(trust)) = (Config::load(&paths.config), Trust::load(&paths.state)) else {
        return NextPart {
            title: "This login isn't paired with a hub.".to_owned(),
            lines: Vec::new(),
            problems: Vec::new(),
        };
    };
    let (fetched, _) = http::Answer::fetched(http::release(
        &config.hub,
        &config.token,
        trust.last_applied,
    ));
    if let Fetched::Release(signed) = &fetched
        && trust.last_applied != Some(signed.number)
    {
        return newer(paths, &config, &trust, signed);
    }
    let reachable = matches!(fetched, Fetched::Release(_) | Fetched::Nothing);
    let number = match &fetched {
        Fetched::Release(r) => Some(r.number),
        _ => None,
    };
    let trees = http::HubTrees {
        hub: config.hub.clone(),
        token: config.token.clone(),
    };
    let pass = pass::run(
        paths,
        &config,
        &trust,
        fetched,
        &trees,
        true,
        super::Clock::now(),
    );
    let title = match number {
        Some(n) => format!("The hub's latest is update {n}, which this machine has."),
        None if reachable => "The hub has no update yet.".to_owned(),
        None => "The hub can't be reached right now.".to_owned(),
    };
    let lines = pass
        .lines
        .iter()
        .filter(|l| l.as_str() != "Nothing to change.")
        .map(|l| l.strip_prefix("would ").map_or_else(|| l.clone(), sentence))
        .collect();
    NextPart {
        title,
        lines,
        problems: pass.problems.iter().map(|p| sentence(p)).collect(),
    }
}

/// An update this machine hasn't applied yet: checked as mixtaped checks it, then shown
/// from its own pinned commits.
fn newer(
    paths: &Paths,
    config: &Config,
    trust: &Trust,
    signed: &mixtape_core::release::SignedRelease,
) -> NextPart {
    let checked = match release::check(signed, trust, &config.hub) {
        Ok(c) => c,
        Err(e) => {
            return NextPart {
                title: format!("The hub's update {} is refused here.", signed.number),
                lines: Vec::new(),
                problems: vec![sentence(&e)],
            };
        }
    };
    match preview::preview(paths, config, checked.release.manifest()) {
        Ok(p) => {
            let mut lines = vec!["mixtaped applies it within a minute.".to_owned()];
            lines.extend(p.lines);
            NextPart {
                title: p.headline,
                lines,
                problems: p.problems.iter().map(|p| sentence(p)).collect(),
            }
        }
        Err(e) => NextPart {
            title: format!(
                "The hub has update {}, which can't be shown yet.",
                signed.number
            ),
            lines: Vec::new(),
            problems: vec![sentence(&e)],
        },
    }
}

pub(crate) async fn next(State(ui): State<Ui>) -> Response {
    let part = tokio::task::spawn_blocking(move || next_part(&ui)).await;
    match part.map(|p| p.render()) {
        Ok(Ok(html)) => Html(html).into_response(),
        _ => super::failed(),
    }
}
