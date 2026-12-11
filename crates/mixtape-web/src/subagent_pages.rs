//! The Subagents pages (decision 0028): listing Claude Code's
//! subagent definitions in Mixtape (`<knowledge>/agents/<name>.md`) and the ones found in
//! agents' own folders on the hub's machine; each definition's page; New subagent; the
//! editor; Delete; Bring in, Take this machine's (after Compare) and Leave outside.
//!
//! Each handler checks the passkey session and CSRF token, calls
//! [`crate::subagent_ops`] for the change and commits it through
//! [`crate::change::commit_change`]; reading goes through `mixtape_fs::subagents`.
//! Subagents is opt-in (off by default in Settings); when enabled it sits in the primary
//! rail right after MCP wearing its own indigo stripe.

use std::collections::{BTreeSet, HashSet};

use askama::Template;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Response};
use mixtape_core::catalog::{Keep, KeepKind};
use mixtape_core::kernel::{Scope, Slug};
use mixtape_core::proposal::State as ProposalStage;
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_fs::library;
use mixtape_fs::subagents::{self, OutsideAgent, State as Standing};
use serde::Deserialize;

use crate::change::{
    ChangeError, Outcome, Owner, SignedIn, commit_change, csrf_form, render_html,
    render_html_status, respond,
};
use crate::edit::wants_json;
use crate::import::{Compare, FileLine, TextPair};
use crate::mcp::field;
use crate::subagent_ops::{self, Planned};
use crate::views::Page;
use crate::{AppError, AppState, ListQuery, markdown, skill_ops};

/// Where the list lives.
const LIST: &str = "/subagents";

/// One definition in Mixtape, as the list shows it.
pub(crate) struct StoredRow {
    pub name: String,
    pub description: String,
    /// Why machines skip it or Mixtape can't read it; empty when fine.
    pub problem: String,
}

/// One definition in an agent's own folder on this machine that Mixtape doesn't hold as its link.
pub(crate) struct OutsideRow {
    pub key: String,
    pub name: String,
    pub shown: String,
    pub agent: &'static str,
    pub icon: &'static str,
    pub description: String,
    /// `new`, `same`, `differs` or `blocked`.
    pub state: &'static str,
    pub note: String,
}

/// One outside subagent reported by another paired machine (`HarnessReport::subagents_outside`).
#[derive(Clone, Debug)]
pub(crate) struct RemoteOutsideRow {
    pub machine: String,
    pub key: String,
    /// Machine-qualified key recorded in `[keep]` (`subagent:<machine_lower>:<shown>`).
    pub keep_key: String,
    pub name: String,
    pub shown: String,
    pub agent: &'static str,
    pub agent_id: &'static str,
    pub icon: &'static str,
    pub format: String,
    pub description: String,
    /// `new`, `same`, `differs`, `pending`, or `blocked`.
    pub state: &'static str,
    pub note: String,
    pub has_secret: bool,
    /// Waiting `Kind::Subagent` proposal id on the hub, when staged.
    pub proposal_id: String,
}

pub(crate) struct ListView {
    pub stored: Vec<StoredRow>,
    pub outside: Vec<OutsideRow>,
    pub remote_outside: Vec<RemoteOutsideRow>,
    pub proposals: crate::proposal_review::FromMachines,
    /// How many outside subagents (local + remote) the owner chose to leave outside.
    pub kept: usize,
    /// Count of distinct new subagents ready for 1-click Import / Import all.
    pub importable: usize,
}

#[derive(Template)]
#[template(path = "subagents_off.html")]
struct OffPage {
    page: Page,
}

#[derive(Template)]
#[template(path = "subagents.html")]
struct ListPage {
    page: Page,
    v: ListView,
}

/// Whether the owner turned Subagents on in Settings.
pub(crate) fn enabled(s: &AppState) -> bool {
    s.writer.as_ref().is_some_and(|w| w.settings().subagents)
}

csrf_form! {
    pub(crate) struct SwitchForm {
        #[serde(default)]
        mode: String,
        #[serde(default)]
        next: String,
    }
}

/// POST /settings/subagents: turns the Subagents section on or off.
pub(crate) async fn settings_save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w, body: Form(f), ..
    }: Owner<Form<SwitchForm>>,
) -> Result<Response, AppError> {
    let on = match f.mode.as_str() {
        "on" | "true" | "1" => true,
        "off" | "false" | "0" => false,
        _ => {
            return Ok(crate::change::form_error(
                &headers,
                AppError::Bad("Subagents must be on or off.".into()),
            ));
        }
    };
    if let Err(e) = w.save_settings(crate::edit::Settings {
        subagents: on,
        ..w.settings()
    }) {
        return Ok(crate::change::form_error(&headers, AppError::Bad(e)));
    }
    s.ui_events.bump();
    let next = if f.next.is_empty() {
        "/settings#subagents".to_owned()
    } else {
        crate::auth::safe_next(&f.next)
    };
    Ok(crate::edit::settings_saved(&headers, &next))
}

fn keep_of(s: &AppState) -> Keep {
    library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep)
}

fn outside_of(s: &AppState) -> Vec<OutsideAgent> {
    subagents::outside(&s.sources.home, &s.sources.knowledge, &keep_of(s))
}

fn outside_row(o: &OutsideAgent) -> OutsideRow {
    let (state, note) = match &o.state {
        Standing::New => {
            let note = match o.format {
                mixtape_harness::commands::Format::Codex => {
                    "Converted from Codex TOML into Mixtape's format and synced across your machines."
                        .to_owned()
                }
                mixtape_harness::commands::Format::OpenCode => {
                    "Converted from OpenCode into Mixtape's format and synced across your machines."
                        .to_owned()
                }
                mixtape_harness::commands::Format::Claude => String::new(),
            };
            ("new", note)
        }
        Standing::Same => (
            "same",
            "Same as Mixtape's; the next update links Mixtape's copy in its place.".to_owned(),
        ),
        Standing::Differs => (
            "differs",
            "Mixtape has another subagent of this name. Compare them first.".to_owned(),
        ),
        Standing::Blocked(why) => ("blocked", format!("{why}.").replace("..", ".")),
    };
    OutsideRow {
        key: o.key.clone(),
        name: o.name.clone(),
        shown: o.shown.clone(),
        agent: o.kind.display_name(),
        icon: crate::assets::agent_mark(o.kind),
        description: o.description.clone(),
        state,
        note,
    }
}

/// Collects remote outside subagents reported by paired machines other than the hub,
/// matched against waiting/approved `Kind::Subagent` proposals and machine-qualified
/// `[keep]` entries (`subagent:<machine_lower>:<shown>`). Returns `(rows, kept_count)`.
#[allow(clippy::too_many_lines)]
pub(crate) fn remote_outside_rows(
    s: &AppState,
    stored: &[subagents::Stored],
    keep: &Keep,
) -> (Vec<RemoteOutsideRow>, usize) {
    let Some(w) = &s.writer else {
        return (Vec::new(), 0);
    };
    let clients = w.clients.list();
    let waiting = crate::proposal_review::waiting_subagents(s);
    let stored_names: BTreeSet<&str> = stored.iter().map(|d| d.name.as_str()).collect();
    let mut rows = Vec::new();
    let mut kept_count = 0usize;
    let mut seen: BTreeSet<(String, &'static str, String)> = BTreeSet::new();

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
            .filter(|st| {
                st.kind == mixtape_core::proposal::Kind::Subagent
                    && st.state == ProposalStage::Approved
            })
            .map(|st| st.name)
            .collect();
        let machine_lower = client.machine.to_ascii_lowercase();
        for harness in &report.harnesses {
            for sub in &harness.subagents_outside {
                let keep_key = Keep::remote_key(KeepKind::Subagent, &client.machine, &sub.shown);
                if keep.items.contains(&keep_key) {
                    kept_count += 1;
                    continue;
                }
                if !seen.insert((machine_lower.clone(), harness.kind.id(), sub.shown.clone())) {
                    continue;
                }
                let in_mixtape = stored_names.contains(sub.name.as_str());
                let matched_proposal = waiting
                    .iter()
                    .find(|p| p.client_id == client.id && p.proposal.found == sub.shown)
                    .or_else(|| {
                        waiting.iter().find(|p| {
                            p.client_id == client.id
                                && p.proposal.found.is_empty()
                                && p.proposal.name == sub.name
                        })
                    });
                if in_mixtape && matched_proposal.is_none() && approved_names.contains(&sub.name) {
                    continue;
                }
                let (state, note, proposal_id) = if sub.has_secret || sub.blocked.is_some() {
                    let msg = sub.blocked.clone().unwrap_or_else(|| {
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
                    let current = Slug::new(&sub.name)
                        .ok()
                        .and_then(|slug| subagents::read(&s.sources.knowledge, &slug).ok());
                    if let (Some(ours), Some(theirs)) = (current.as_deref(), incoming.as_deref()) {
                        if ours.as_bytes() == theirs {
                            continue;
                        }
                        (
                            "differs",
                            format!(
                                "Mixtape has another subagent of this name. Review the proposal from {} above.",
                                client.machine
                            ),
                            prop.id.clone(),
                        )
                    } else {
                        (
                            "new",
                            format!(
                                "Staged from {}. Import copies it into Mixtape and syncs it to your machines.",
                                client.machine
                            ),
                            prop.id.clone(),
                        )
                    }
                } else if in_mixtape {
                    (
                        "same",
                        "A subagent of this name is already in Mixtape.".to_owned(),
                        String::new(),
                    )
                } else {
                    (
                        "pending",
                        format!(
                            "Waiting for {} to stage its contents on its next check-in.",
                            client.machine
                        ),
                        String::new(),
                    )
                };
                rows.push(RemoteOutsideRow {
                    machine: client.machine.clone(),
                    key: sub.key.clone(),
                    keep_key,
                    name: sub.name.clone(),
                    shown: sub.shown.clone(),
                    agent: harness.kind.display_name(),
                    agent_id: harness.kind.id(),
                    icon: crate::assets::agent_mark(harness.kind),
                    format: sub.format.clone(),
                    description: sub.description.clone(),
                    state,
                    note,
                    has_secret: sub.has_secret,
                    proposal_id,
                });
            }
        }
    }
    rows.sort_by(|a, b| {
        (
            a.machine.to_ascii_lowercase(),
            a.name.as_str(),
            a.shown.as_str(),
        )
            .cmp(&(
                b.machine.to_ascii_lowercase(),
                b.name.as_str(),
                b.shown.as_str(),
            ))
    });
    (rows, kept_count)
}

/// Whether `key` matches any remote machine's outside subagent keep key.
/// Returns `(keep_key, label, machine, shown)`.
pub(crate) fn find_remote_keep(
    s: &AppState,
    key: &str,
) -> Option<(String, String, String, String)> {
    let keep = keep_of(s);
    let stored = subagents::list(&s.sources.knowledge);
    let (remote, _) = remote_outside_rows(s, &stored, &keep);
    remote.into_iter().find(|r| r.keep_key == key).map(|r| {
        let label = format!("{} on {}", r.shown, r.machine);
        (r.keep_key, label, r.machine, r.shown)
    })
}

/// The list's rows: the store, pending subagent proposals, and local + remote outside items.
pub(crate) fn list_view(s: &AppState) -> ListView {
    let raw_stored = subagents::list(&s.sources.knowledge);
    let keep = keep_of(s);
    let (remote_outside, kept_remote) = remote_outside_rows(s, &raw_stored, &keep);
    let stored: Vec<StoredRow> = raw_stored
        .into_iter()
        .map(|d| StoredRow {
            description: d.header.map_or_default(|h| h.description),
            name: d.name,
            problem: d.problem.unwrap_or_default(),
        })
        .collect();
    let all = subagents::outside(&s.sources.home, &s.sources.knowledge, &keep);
    let kept = all.iter().filter(|o| o.kept).count() + kept_remote;
    let outside: Vec<OutsideRow> = all.iter().filter(|o| !o.kept).map(outside_row).collect();
    let proposals = crate::proposal_review::for_subagents(s);
    let mut importable_names: BTreeSet<&str> = BTreeSet::new();
    for o in &outside {
        if o.state == "new" {
            importable_names.insert(o.name.as_str());
        }
    }
    for r in &remote_outside {
        if r.state == "new" && !r.proposal_id.is_empty() {
            importable_names.insert(r.name.as_str());
        }
    }
    let importable = importable_names.len();
    ListView {
        stored,
        outside,
        remote_outside,
        proposals,
        kept,
        importable,
    }
}

fn subagents_detail(stored: usize, outside: usize) -> String {
    match (stored, outside) {
        (0, 0) => "None yet".to_owned(),
        (_, 0) => "In Mixtape".to_owned(),
        (_, out) => format!("{out} outside Mixtape"),
    }
}

/// Home's Subagents tile, wearing the indigo stripe right after MCP when enabled.
pub(crate) fn home_tile(s: &AppState) -> crate::views::Tile {
    let v = list_view(s);
    let outside_count = v.outside.len() + v.remote_outside.len();
    crate::views::Tile {
        stripe: crate::views::stripe(LIST),
        label: "Subagents",
        count: v.stored.len(),
        detail: subagents_detail(v.stored.len(), outside_count),
        href: LIST,
    }
}

/// Home's Subagents tile when the hub otherwise holds nothing yet, only if any subagent exists.
pub(crate) fn home_tile_if_any(s: &AppState) -> Option<crate::views::Tile> {
    let v = list_view(s);
    let outside_count = v.outside.len() + v.remote_outside.len();
    if v.stored.is_empty() && outside_count == 0 && v.proposals.rows.is_empty() {
        return None;
    }
    Some(crate::views::Tile {
        stripe: crate::views::stripe(LIST),
        label: "Subagents",
        count: v.stored.len(),
        detail: subagents_detail(v.stored.len(), outside_count),
        href: LIST,
    })
}

/// GET /subagents
pub(crate) async fn list(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> Result<Response, AppError> {
    if !enabled(&s) {
        let frame = s.frame().await?;
        let mut page = s.page_frame(&headers, LIST, "Subagents", &frame);
        q.apply(&mut page, &s);
        return render_html(OffPage { page });
    }
    let snap = s.snapshot().await?;
    let v = list_view(&s);
    let mut page = s.page(&headers, LIST, "Subagents", &snap, &Scope::Global, false);
    page.totals = format!(
        "{} in Mixtape · {} outside",
        v.stored.len(),
        v.outside.len() + v.remote_outside.len()
    );
    q.apply(&mut page, &s);
    render_html(ListPage { page, v })
}

// ---------------------------------------------------------------- one definition

pub(crate) struct DetailView {
    pub name: String,
    pub description: String,
    pub fields: Vec<(String, String)>,
    pub file: String,
    pub problem: String,
    /// The prompt, sanitised; empty when the file can't be read as a definition.
    pub body_html: String,
    /// The raw text, shown only when the definition has a problem.
    pub raw: String,
}

#[derive(Template)]
#[template(path = "subagent.html")]
struct DetailPage {
    page: Page,
    v: DetailView,
}

fn slug(name: &str) -> Result<Slug, AppError> {
    Slug::new(name).map_err(|_| AppError::NotFound)
}

/// GET /subagents/{name}
pub(crate) async fn detail(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ListQuery>,
) -> Result<Html<String>, AppError> {
    let name = slug(&name)?;
    let stored = subagents::list(&s.sources.knowledge)
        .into_iter()
        .find(|d| d.name == name.as_str())
        .ok_or(AppError::NotFound)?;
    let raw = if stored.problem.is_some() {
        subagents::read(&s.sources.knowledge, &name).unwrap_or_default()
    } else {
        String::new()
    };
    let body_html = if stored.header.is_some() {
        markdown::render(
            &Untrusted::new(Markdown(stored.body.clone())),
            &HashSet::new(),
        )
    } else {
        String::new()
    };
    let v = DetailView {
        description: stored
            .header
            .as_ref()
            .map_or_default(|h| h.description.clone()),
        fields: stored.header.map_or_default(|h| h.fields),
        name: stored.name,
        file: stored.file,
        problem: stored.problem.unwrap_or_default(),
        body_html,
        raw,
    };
    let snap = s.snapshot().await?;
    let mut page = s.page(&headers, LIST, v.name.clone(), &snap, &Scope::Global, false);
    page.is_detail = true;
    page.back_href = Some(LIST.to_owned());
    "Subagent · Claude Code".clone_into(&mut page.totals);
    page.edit_href = s
        .writer
        .is_some()
        .then(|| format!("/subagents/{name}/edit"));
    q.apply(&mut page, &s);
    Ok(Html(DetailPage { page, v }.render()?))
}

// ---------------------------------------------------------------- new

#[derive(Template)]
#[template(path = "subagent_new.html")]
struct NewPage {
    page: Page,
    name: String,
    description: String,
    error: String,
    max: usize,
}

async fn new_page(
    s: &AppState,
    headers: &HeaderMap,
    name: &str,
    description: &str,
    error: String,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(headers, LIST, "New subagent", &snap, &Scope::Global, false);
    page.back_href = Some(LIST.to_owned());
    "Claude Code".clone_into(&mut page.totals);
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    render_html_status(
        status,
        NewPage {
            page,
            name: name.to_owned(),
            description: description.to_owned(),
            error,
            max: skill_ops::MAX_DESCRIPTION,
        },
    )
}

/// GET /subagents/new
pub(crate) async fn new_form(
    State(s): State<AppState>,
    _signed_in: SignedIn,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    new_page(&s, &headers, "", "", String::new()).await
}

/// Commits a planned change with the form's CSRF token.
async fn commit(
    s: &AppState,
    headers: &HeaderMap,
    form: &[(String, String)],
    plan: Planned,
) -> Result<Outcome, ChangeError> {
    let (repos, apply) = plan;
    commit_change(s, headers, field(form, "csrf"), repos, apply).await
}

/// POST /subagents/new
pub(crate) async fn create(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let raw = field(&form, "name").trim().to_owned();
    let description = field(&form, "description").to_owned();
    let fail = |msg: String| {
        let (s, headers, raw, description) = (&s, &headers, &raw, &description);
        async move {
            if wants_json(headers) {
                Ok(ChangeError::Refused(msg).into_response(headers))
            } else {
                new_page(s, headers, raw, description, msg).await
            }
        }
    };
    let name = match Slug::new(&raw) {
        Ok(n) if n.as_str() != "new" => n,
        Ok(_) => {
            return fail("\"new\" is reserved; pick another name.".to_owned()).await;
        }
        Err(_) => {
            return fail(
                "Name it with lowercase letters, digits and single hyphens, such as code-reviewer (at most 64)."
                    .to_owned(),
            )
            .await;
        }
    };
    let plan = match subagent_ops::plan_create(&s.sources.knowledge, &name, &description) {
        Ok(p) => p,
        Err(msg) => return fail(msg).await,
    };
    let next = format!("/subagents/{name}");
    match commit(&s, &headers, &form, plan).await {
        Ok(o) => Ok(respond(&s, &headers, &o, &next).await),
        Err(ChangeError::Refused(msg)) => fail(msg).await,
        Err(e) => Ok(e.into_response(&headers)),
    }
}

// ---------------------------------------------------------------- edit and delete

const EDIT_NOTE: &str = "The frontmatter needs the file's name and a one-line description: Claude Code reads them to decide when to use the subagent. Other keys (tools, model, color) are kept as written.";

async fn edit_page(
    s: &AppState,
    headers: &HeaderMap,
    name: &Slug,
    text: String,
    base: String,
    error: String,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(
        headers,
        LIST,
        format!("Edit {name}"),
        &snap,
        &Scope::Global,
        false,
    );
    page.back_href = Some(format!("/subagents/{name}"));
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    let send_on_save = s.writer.is_some();
    Ok((
        status,
        Html(
            crate::edit::EditPage {
                page,
                shown: subagents::rel(name),
                text,
                base,
                back: format!("/subagents/{name}"),
                error,
                note: EDIT_NOTE.to_owned(),
                send_on_save,
                preview: true,
            }
            .render()?,
        ),
    )
        .into_response())
}

/// GET /subagents/{name}/edit
pub(crate) async fn edit_form(
    State(s): State<AppState>,
    _signed_in: SignedIn,
    headers: HeaderMap,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    let name = slug(&name)?;
    let text = subagents::read(&s.sources.knowledge, &name)
        .map_err(|why| AppError::Bad(format!("agents/{name}.md: {why}.")))?;
    let base = mixtape_fs::edit::content_hash(&text);
    edit_page(&s, &headers, &name, text, base, String::new()).await
}

/// POST /subagents/{name}/edit
pub(crate) async fn save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let name = slug(&name)?;
    let (text, base) = (field(&form, "text"), field(&form, "base"));
    let fail = |msg: String| {
        let (s, headers, name) = (&s, &headers, &name);
        async move {
            if wants_json(headers) {
                Ok(ChangeError::Refused(msg).into_response(headers))
            } else {
                edit_page(s, headers, name, text.to_owned(), base.to_owned(), msg).await
            }
        }
    };
    let plan = match subagent_ops::plan_save(&s.sources.knowledge, &name, text, base) {
        Ok(p) => p,
        Err(msg) => return fail(msg).await,
    };
    let next = format!("/subagents/{name}");
    match commit(&s, &headers, &form, plan).await {
        Ok(o) => Ok(respond(&s, &headers, &o, &next).await),
        Err(ChangeError::Refused(msg)) => fail(msg).await,
        Err(e) => Ok(e.into_response(&headers)),
    }
}

/// POST /subagents/{name}/delete
pub(crate) async fn delete(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let name = slug(&name)?;
    let answer = match subagent_ops::plan_delete(&s.sources.knowledge, &name) {
        Ok(plan) => commit(&s, &headers, &form, plan).await,
        Err(msg) => Err(ChangeError::Refused(msg)),
    };
    Ok(match answer {
        Ok(o) => respond(&s, &headers, &o, &format!("{LIST}?done=subagent-deleted")).await,
        Err(e) => e.into_response(&headers),
    })
}

// ---------------------------------------------------------------- outside Mixtape

/// The outside definition `key` names, found again in a fresh scan.
fn find(s: &AppState, key: &str) -> Option<OutsideAgent> {
    outside_of(s).into_iter().find(|o| o.key == key)
}

/// POST /import/subagent: Bring into Mixtape, or with `theirs=1` take this machine's copy
/// in place of Mixtape's (after Compare).
pub(crate) async fn bring_in(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Form(form), ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let gone = "That subagent isn't outside Mixtape any more. Nothing changed.";
    let Some(item) = find(&s, field(&form, "key")) else {
        return Ok(ChangeError::Refused(gone.to_owned()).into_response(&headers));
    };
    let theirs = field(&form, "theirs") == "1";
    let next = format!("/subagents/{}", item.name);
    let answer = match subagent_ops::plan_bring_in(&s.sources.knowledge, &item, theirs) {
        Ok(Some(plan)) => commit(&s, &headers, &form, plan).await,
        Ok(None) => Ok(Outcome::Unchanged),
        Err(msg) => Err(ChangeError::Refused(msg)),
    };
    Ok(match answer {
        Ok(o) => respond(&s, &headers, &o, &next).await,
        Err(e) => e.into_response(&headers),
    })
}

/// POST /import/subagents: Bring in every clean, non-clashing outside subagent (local
/// new files plus staged non-replacing proposals from paired machines) in one commit.
pub(crate) async fn bring_all(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        body: Form(form),
        ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let mut entries: Vec<(Slug, String, String)> = Vec::new();
    let mut seen: BTreeSet<Slug> = BTreeSet::new();
    let mut approved_proposals: Vec<String> = Vec::new();

    for item in outside_of(&s) {
        if item.kept || item.state != Standing::New {
            continue;
        }
        let Ok(slug) = Slug::new(&item.name) else {
            continue;
        };
        if !seen.insert(slug.clone()) {
            continue;
        }
        let Ok(text) = subagents::outside_text(&item) else {
            continue;
        };
        entries.push((slug, text, item.shown));
    }

    for prop in crate::proposal_review::waiting_subagents(&s) {
        if crate::proposals::validate(&prop.proposal).is_err() {
            continue;
        }
        let Ok(slug) = Slug::new(&prop.proposal.name) else {
            continue;
        };
        if subagents::exists(&s.sources.knowledge, &slug) || !seen.insert(slug.clone()) {
            continue;
        }
        let Ok(files) = prop.files() else {
            continue;
        };
        let Some((_, bytes, _)) = files.into_iter().next() else {
            continue;
        };
        let Ok(text) = String::from_utf8(bytes) else {
            continue;
        };
        approved_proposals.push(prop.id.clone());
        entries.push((
            slug,
            text,
            format!("{} ({})", prop.proposal.found, prop.machine),
        ));
    }

    let answer = match subagent_ops::plan_bring_batch(&s.sources.knowledge, entries) {
        Ok(Some(plan)) => commit(&s, &headers, &form, plan).await,
        Ok(None) => Ok(Outcome::Unchanged),
        Err(msg) => Err(ChangeError::Refused(msg)),
    };
    if answer.is_ok() && !approved_proposals.is_empty() {
        let now = crate::clients::now();
        for id in approved_proposals {
            let _ = w
                .proposals
                .decide(&id, ProposalStage::Approved, "Brought into Mixtape.", now);
        }
        s.ui_events.bump();
    }
    Ok(match answer {
        Ok(o) => respond(&s, &headers, &o, &format!("{LIST}?done=imported")).await,
        Err(e) => e.into_response(&headers),
    })
}

/// POST /import/subagent/keep: Leave it outside, recorded in `[keep]` (local or
/// machine-qualified remote key). For remote items, also declines any waiting proposal for
/// that exact machine + path so it is no longer offered for import.
pub(crate) async fn keep(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        body: Form(form),
        ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let raw_key = field(&form, "key");
    let mut remote_kept: Option<(String, String)> = None;
    let plan = if let Some(item) = find(&s, raw_key).filter(|o| !o.kept) {
        subagent_ops::plan_keep(&s.sources.knowledge, &item)
    } else if let Some((keep_key, label, machine, shown)) = find_remote_keep(&s, raw_key) {
        remote_kept = Some((machine, shown));
        subagent_ops::plan_keep_key(&s.sources.knowledge, &keep_key, &label)
    } else {
        let gone = "That subagent isn't outside Mixtape any more. Nothing changed.";
        return Ok(ChangeError::Refused(gone.to_owned()).into_response(&headers));
    };
    let answer = commit(&s, &headers, &form, plan).await;
    if answer.is_ok()
        && let Some((machine, shown)) = remote_kept
    {
        let now = crate::clients::now();
        let clients = w.clients.list();
        for prop in w.proposals.waiting(&clients) {
            if prop.proposal.kind == mixtape_core::proposal::Kind::Subagent
                && prop.machine.eq_ignore_ascii_case(&machine)
                && prop.proposal.found == shown
            {
                let _ = w.proposals.decide(
                    &prop.id,
                    ProposalStage::Declined,
                    "Left outside on the hub.",
                    now,
                );
            }
        }
        s.ui_events.bump();
    }
    Ok(match answer {
        Ok(o) => respond(&s, &headers, &o, &format!("{LIST}?done=kept")).await,
        Err(e) => e.into_response(&headers),
    })
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct CompareQuery {
    #[serde(default)]
    key: String,
}

/// GET /import/subagent/compare: Mixtape's definition beside this machine's.
pub(crate) async fn compare(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<CompareQuery>,
) -> Result<Html<String>, AppError> {
    let item = find(&s, &q.key)
        .filter(|o| o.state == Standing::Differs)
        .ok_or(AppError::NotFound)?;
    let name = slug(&item.name)?;
    let ours = subagents::read(&s.sources.knowledge, &name).map_err(AppError::Bad)?;
    let theirs = subagents::outside_text(&item).map_err(AppError::Bad)?;
    let snap = s.snapshot().await?;
    let mut page = s.page(
        &headers,
        LIST,
        format!("Compare {name}"),
        &snap,
        &Scope::Global,
        false,
    );
    page.back_href = Some(LIST.to_owned());
    let file = format!("{name}.md");
    let v = Compare {
        left: format!("Mixtape's copy ({})", subagents::rel(&name)),
        right: format!("This machine's, {}", item.shown),
        files: vec![FileLine {
            name: file.clone(),
            state: "differs",
            label: "Differs",
        }],
        texts: vec![TextPair {
            num: "II".to_owned(),
            name: file,
            left: ours,
            right: theirs,
        }],
        key: Some(item.key.clone()),
        take: "/import/subagent".to_owned(),
        back: LIST.to_owned(),
    };
    Ok(Html(crate::import::ComparePage { page, v }.render()?))
}
