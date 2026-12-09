//! What Local Mixtape changes: bringing something found here into Mixtape as a proposal
//! (kept in the outbox until the hub has it), and turning a skill or hook off on this
//! machine only. Every change is a POST that the gate has checked comes from this page;
//! each handler checks the page's CSRF token before anything else.

use askama::Template;
use axum::Form;
use axum::extract::{Query, State};
use axum::http::StatusCode;
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::distribution::Overrides;
use mixtape_core::proposal::{State as Decided, Status};
use serde::Deserialize;

use super::page::Frame;
use super::{Clock, Ui, failed, when};
use crate::config::Config;
use crate::{bring, http, outbox, overrides};

fn refused() -> Response {
    (
        StatusCode::FORBIDDEN,
        "Changes are accepted only from Local Mixtape's own page.\n",
    )
        .into_response()
}

fn to(ui: &Ui, path: &str, done: &str) -> Response {
    Redirect::to(&format!("{}{path}?done={done}", ui.gate.base())).into_response()
}

#[derive(Debug, Deserialize)]
pub(crate) struct BringForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    key: String,
}

/// Bring into Mixtape: the item becomes a proposal in the outbox, which is sent at once
/// when the hub answers.
pub(crate) async fn bring(State(ui): State<Ui>, Form(f): Form<BringForm>) -> Response {
    if !ui.gate.csrf_ok(&f.csrf) {
        return refused();
    }
    let paths = ui.paths.clone();
    let done = tokio::task::spawn_blocking(move || -> Result<&'static str, String> {
        let proposal = bring::proposal_for(&paths, &f.key)?;
        outbox::queue(&paths.outbox, proposal, Clock::now())?;
        let Ok(config) = Config::load(&paths.config) else {
            return Ok("queued");
        };
        let flushed = outbox::flush(&paths.outbox, &config);
        Ok(if !flushed.refused.is_empty() {
            "refused"
        } else if flushed.later.is_some() {
            "queued"
        } else {
            "sent"
        })
    })
    .await;
    match done {
        Ok(Ok(code)) => to(&ui, "proposals", code),
        Ok(Err(why)) => Html(super::message_page(&ui, "Not brought in", &why)).into_response(),
        Err(_) => failed(),
    }
}

/// One proposal as the page shows it.
#[derive(Clone, Debug)]
pub(crate) struct Row {
    pub name: String,
    pub kind: &'static str,
    pub state: String,
    /// The state is a problem (refused, declined).
    pub warn: bool,
    /// A refused one can be removed from the queue.
    pub key: Option<String>,
}

#[derive(Template)]
#[template(path = "ui/proposals.html")]
pub(crate) struct ProposalsPage {
    pub page: Frame,
    pub queued: Vec<Row>,
}

#[derive(Template)]
#[template(path = "ui/proposals_hub.html")]
pub(crate) struct HubPart {
    pub rows: Vec<Row>,
    pub problem: Option<String>,
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct Done {
    #[serde(default)]
    done: String,
}

fn notice(done: &str) -> &'static str {
    match done {
        "sent" => "Sent. Approve it on the hub.",
        "queued" => "Kept here until the hub can be reached.",
        "refused" => "The hub refused it.",
        "removed" => "Removed.",
        _ => "",
    }
}

/// The proposals page: what waits here for the hub, then (loaded after the page, since
/// it asks the hub) what the hub has and what was decided.
pub(crate) async fn proposals(State(ui): State<Ui>, Query(q): Query<Done>) -> Response {
    let mut page = Frame::new(&ui, "proposals", "Proposals");
    notice(&q.done).clone_into(&mut page.notice);
    if let Ok(c) = Config::load(&ui.paths.config) {
        page.set_machine(&c);
    }
    let queued = outbox::list(&ui.paths.outbox)
        .into_iter()
        .map(|q| Row {
            name: q.proposal.name,
            kind: q.proposal.kind.word(),
            warn: q.refused.is_some(),
            state: q.refused.map_or_else(
                || {
                    format!(
                        "Waiting to reach the hub · {}",
                        when(q.queued, Clock::now())
                    )
                },
                |why| format!("Refused: {why}"),
            ),
            key: Some(q.proposal.key),
        })
        .collect();
    match (ProposalsPage { page, queued }).render() {
        Ok(html) => Html(html).into_response(),
        Err(_) => failed(),
    }
}

fn status_row(s: &Status, now: u64) -> Row {
    let (state, warn) = match s.state {
        Decided::Waiting => (
            format!("Waiting for you on the hub · sent {}", when(s.at, now)),
            false,
        ),
        Decided::Approved => (format!("In Mixtape · {}", when(s.at, now)), false),
        Decided::Declined => (format!("Declined · {}", when(s.at, now)), true),
    };
    let state = if s.note.is_empty() {
        state
    } else {
        format!("{state} · {}", s.note)
    };
    Row {
        name: s.name.clone(),
        kind: s.kind.word(),
        state,
        warn,
        key: None,
    }
}

pub(crate) async fn proposals_hub(State(ui): State<Ui>) -> Response {
    let paths = ui.paths.clone();
    let part = tokio::task::spawn_blocking(move || {
        let Ok(config) = Config::load(&paths.config) else {
            return HubPart {
                rows: Vec::new(),
                problem: Some("This login isn't paired with a hub.".to_owned()),
            };
        };
        match http::proposals(&config.hub, &config.token) {
            Ok(list) => HubPart {
                rows: list.iter().map(|s| status_row(s, Clock::now())).collect(),
                problem: None,
            },
            Err(e) => HubPart {
                rows: Vec::new(),
                problem: Some(format!("The hub can't be reached right now ({e}).")),
            },
        }
    })
    .await;
    match part.map(|p| p.render()) {
        Ok(Ok(html)) => Html(html).into_response(),
        _ => failed(),
    }
}

#[derive(Debug, Deserialize)]
pub(crate) struct KeyForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    key: String,
}

/// Send now: tries every queued proposal again.
pub(crate) async fn send_now(State(ui): State<Ui>, Form(f): Form<KeyForm>) -> Response {
    if !ui.gate.csrf_ok(&f.csrf) {
        return refused();
    }
    let paths = ui.paths.clone();
    let done = tokio::task::spawn_blocking(move || {
        let Ok(config) = Config::load(&paths.config) else {
            return "queued";
        };
        let flushed = outbox::flush(&paths.outbox, &config);
        if !flushed.refused.is_empty() {
            "refused"
        } else if flushed.later.is_some() {
            "queued"
        } else {
            "sent"
        }
    })
    .await
    .unwrap_or("queued");
    to(&ui, "proposals", done)
}

/// Removes a proposal from the queue (one the hub refused, or one not sent yet).
pub(crate) async fn remove(State(ui): State<Ui>, Form(f): Form<KeyForm>) -> Response {
    if !ui.gate.csrf_ok(&f.csrf) {
        return refused();
    }
    outbox::remove(&ui.paths.outbox, &f.key);
    to(&ui, "proposals", "removed")
}

// ---------------------------------------------------------------- off on this machine

/// One skill or hook Mixtape sends, and whether it is off here.
#[derive(Clone, Debug)]
pub(crate) struct Switch {
    pub kind: &'static str,
    pub name: String,
    pub on: bool,
}

#[derive(Template)]
#[template(path = "ui/off.html")]
pub(crate) struct OffPage {
    pub page: Frame,
    pub skills: Vec<Switch>,
    pub hooks: Vec<Switch>,
    pub problem: Option<String>,
}

/// What Mixtape sends here, from the local copies, with this machine's switches.
pub(crate) async fn off_page(State(ui): State<Ui>, Query(q): Query<Done>) -> Response {
    let mut page = Frame::new(&ui, "off", "On this machine");
    match q.done.as_str() {
        "off" => "Off here. mxtp removes it within a minute.",
        "on" => "On here again. mxtp restores it within a minute.",
        _ => "",
    }
    .clone_into(&mut page.notice);
    if let Ok(c) = Config::load(&ui.paths.config) {
        page.set_machine(&c);
    }
    let paths = ui.paths.clone();
    let built = tokio::task::spawn_blocking(move || {
        let sources = bring::local_sources(&paths);
        let mut desired =
            crate::desired::read(Some(&sources.knowledge), sources.public_skills.as_deref());
        crate::builtin::add(&paths.builtin_skills, &mut desired, false, &mut Vec::new());
        crate::builtin_artifacts::add(
            &paths,
            Some(&sources.knowledge),
            &mut desired,
            false,
            &mut Vec::new(),
        );
        crate::builtin_dream::add(
            &paths,
            Some(&sources.knowledge),
            &mut desired,
            false,
            &mut Vec::new(),
        );
        let (off, problem) = match overrides::load(&paths.overrides) {
            Ok(o) => (o, None),
            Err(e) => (Overrides::default(), Some(e)),
        };
        let mut skills: Vec<Switch> = desired
            .skills
            .keys()
            .map(|name| Switch {
                kind: "skill",
                on: !off.skills_off.contains(name),
                name: name.clone(),
            })
            .collect();
        // A skill turned off here no longer in the update still shows, so it can be on again.
        for name in &off.skills_off {
            if !desired.skills.contains_key(name) {
                skills.push(Switch {
                    kind: "skill",
                    name: name.clone(),
                    on: false,
                });
            }
        }
        let mut hooks: Vec<Switch> = desired
            .hooks
            .iter()
            .map(|h| Switch {
                kind: "hook",
                on: !off.hooks_off.iter().any(|o| o == h.hook.name.as_str()),
                name: h.hook.name.to_string(),
            })
            .collect();
        hooks.dedup_by(|a, b| a.name == b.name);
        (skills, hooks, problem)
    })
    .await;
    let Ok((skills, hooks, problem)) = built else {
        return failed();
    };
    match (OffPage {
        page,
        skills,
        hooks,
        problem,
    })
    .render()
    {
        Ok(html) => Html(html).into_response(),
        Err(_) => failed(),
    }
}

#[derive(Debug, Deserialize)]
pub(crate) struct SwitchForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    kind: String,
    #[serde(default)]
    name: String,
    /// "1" turns it on here, anything else off.
    #[serde(default)]
    on: String,
}

/// Turns one skill or hook off (or on again) on this machine only.
pub(crate) async fn switch(State(ui): State<Ui>, Form(f): Form<SwitchForm>) -> Response {
    if !ui.gate.csrf_ok(&f.csrf) {
        return refused();
    }
    if mixtape_core::kernel::Slug::new(f.name.as_str()).is_err() {
        return (
            StatusCode::BAD_REQUEST,
            "That isn't a skill or hook name.\n",
        )
            .into_response();
    }
    let on = f.on == "1";
    let path = ui.paths.overrides.clone();
    let saved = tokio::task::spawn_blocking(move || {
        let mut off = overrides::load(&path)?;
        let list = match f.kind.as_str() {
            "skill" => &mut off.skills_off,
            "hook" => &mut off.hooks_off,
            _ => return Err("That isn't a skill or hook.".to_owned()),
        };
        list.retain(|n| n != &f.name);
        if !on {
            list.push(f.name);
            list.sort();
        }
        overrides::save(&path, &off)
    })
    .await;
    match saved {
        Ok(Ok(())) => to(&ui, "off", if on { "on" } else { "off" }),
        Ok(Err(why)) => Html(super::message_page(&ui, "Not changed", &why)).into_response(),
        Err(_) => failed(),
    }
}
