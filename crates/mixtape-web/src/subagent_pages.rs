//! The Subagents pages (decision 0028): a sub-page of Skills listing Claude Code's
//! subagent definitions in Mixtape (`<knowledge>/agents/<name>.md`) and the ones found in
//! agents' own folders on the hub's machine; each definition's page; New subagent; the
//! editor; Delete; Bring in, Take this machine's (after Compare) and Leave outside.
//!
//! Each handler checks the passkey session and CSRF token, calls
//! [`crate::subagent_ops`] for the change and commits it through
//! [`crate::change::commit_change`]; reading goes through `mixtape_fs::subagents`.
//! Subagents sit under the Skills rail item, so the rail keeps its five stripes.

use std::collections::HashSet;

use askama::Template;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::Keep;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_core::untrusted::{Markdown, Untrusted};
use mixtape_fs::library;
use mixtape_fs::subagents::{self, OutsideAgent, State as Standing};
use serde::Deserialize;

use crate::change::{ChangeError, Outcome, commit_change, respond};
use crate::edit::wants_json;
use crate::import::{Compare, FileLine, TextPair};
use crate::mcp::{authorised, field};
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

/// One definition in an agent's own folder that Mixtape doesn't hold as its link.
pub(crate) struct OutsideRow {
    pub key: String,
    pub name: String,
    pub shown: String,
    pub agent: &'static str,
    pub icon: &'static str,
    /// `new`, `same`, `differs` or `blocked`.
    pub state: &'static str,
    pub note: String,
}

pub(crate) struct ListView {
    pub stored: Vec<StoredRow>,
    pub outside: Vec<OutsideRow>,
    /// How many the owner chose to leave outside (not listed).
    pub kept: usize,
}

#[derive(Template)]
#[template(path = "subagents.html")]
struct ListPage {
    page: Page,
    v: ListView,
}

fn keep_of(s: &AppState) -> Keep {
    library::read_placements(&s.sources.knowledge).map_or_default(|(p, _)| p.keep)
}

fn outside_of(s: &AppState) -> Vec<OutsideAgent> {
    subagents::outside(&s.sources.home, &s.sources.knowledge, &keep_of(s))
}

fn outside_row(o: &OutsideAgent) -> OutsideRow {
    let (state, note) = match &o.state {
        Standing::New => ("new", String::new()),
        Standing::Same => (
            "same",
            "The same as Mixtape's; mixtaped puts Mixtape's link in its place with the next update."
                .to_owned(),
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
        state,
        note,
    }
}

/// The list's rows: the store and what is outside it.
pub(crate) fn list_view(s: &AppState) -> ListView {
    let stored = subagents::list(&s.sources.knowledge)
        .into_iter()
        .map(|d| StoredRow {
            description: d.header.map_or_default(|h| h.description),
            name: d.name,
            problem: d.problem.unwrap_or_default(),
        })
        .collect();
    let all = outside_of(s);
    let kept = all.iter().filter(|o| o.kept).count();
    let outside = all.iter().filter(|o| !o.kept).map(outside_row).collect();
    ListView {
        stored,
        outside,
        kept,
    }
}

/// How many definitions the store holds, for the Skills page's link.
pub(crate) fn count(s: &AppState) -> usize {
    subagents::list(&s.sources.knowledge).len()
}

/// GET /subagents
pub(crate) async fn list(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> Result<Html<String>, AppError> {
    let snap = s.snapshot().await?;
    let v = list_view(&s);
    let mut page = s.page(
        &headers,
        "/skills",
        "Subagents",
        &snap,
        &Scope::Global,
        false,
    );
    page.totals = format!(
        "{} in Mixtape · {} outside",
        v.stored.len(),
        v.outside.len()
    );
    q.apply(&mut page, &s);
    Ok(Html(ListPage { page, v }.render()?))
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
    let mut page = s.page(
        &headers,
        "/skills",
        v.name.clone(),
        &snap,
        &Scope::Global,
        false,
    );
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
    let mut page = s.page(
        headers,
        "/skills",
        "New subagent",
        &snap,
        &Scope::Global,
        false,
    );
    page.back_href = Some(LIST.to_owned());
    "Claude Code".clone_into(&mut page.totals);
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    Ok((
        status,
        Html(
            NewPage {
                page,
                name: name.to_owned(),
                description: description.to_owned(),
                error,
                max: skill_ops::MAX_DESCRIPTION,
            }
            .render()?,
        ),
    )
        .into_response())
}

fn signed_out(s: &AppState, headers: &HeaderMap, here: &str) -> Result<Option<Response>, AppError> {
    let w = crate::edit::writer(s)?;
    Ok(w.auth
        .session(headers)
        .is_none()
        .then(|| Redirect::to(&format!("/signin?next={here}")).into_response()))
}

/// GET /subagents/new
pub(crate) async fn new_form(
    State(s): State<AppState>,
    headers: HeaderMap,
) -> Result<Response, AppError> {
    if let Some(r) = signed_out(&s, &headers, "/subagents/new")? {
        return Ok(r);
    }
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
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    if let Some(no) = authorised(&s, &headers, &form) {
        return Ok(no);
    }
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
            return fail("new is the address of this page; pick another name.".to_owned()).await;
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

#[derive(Template)]
#[template(path = "edit.html")]
struct EditPage {
    page: Page,
    shown: String,
    text: String,
    base: String,
    back: String,
    error: String,
    note: String,
    send_on_save: bool,
}

const EDIT_NOTE: &str = "Keep the frontmatter's name the file's name and a one-line description: Claude Code reads them to decide when to use the subagent. Other keys (tools, model, color) are kept as written.";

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
        "/skills",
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
    let send_on_save = s.writer.as_ref().is_some_and(|w| w.settings().send_on_save);
    Ok((
        status,
        Html(
            EditPage {
                page,
                shown: subagents::rel(name),
                text,
                base,
                back: format!("/subagents/{name}"),
                error,
                note: EDIT_NOTE.to_owned(),
                send_on_save,
            }
            .render()?,
        ),
    )
        .into_response())
}

/// GET /subagents/{name}/edit
pub(crate) async fn edit_form(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
) -> Result<Response, AppError> {
    let name = slug(&name)?;
    if let Some(r) = signed_out(&s, &headers, &format!("/subagents/{name}/edit"))? {
        return Ok(r);
    }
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
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    if let Some(no) = authorised(&s, &headers, &form) {
        return Ok(no);
    }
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
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    if let Some(no) = authorised(&s, &headers, &form) {
        return Ok(no);
    }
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
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    if let Some(no) = authorised(&s, &headers, &form) {
        return Ok(no);
    }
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

/// POST /import/subagent/keep: Leave it outside, recorded in `[keep]`.
pub(crate) async fn keep(
    State(s): State<AppState>,
    headers: HeaderMap,
    Form(form): Form<Vec<(String, String)>>,
) -> Result<Response, AppError> {
    if let Some(no) = authorised(&s, &headers, &form) {
        return Ok(no);
    }
    let Some(item) = find(&s, field(&form, "key")).filter(|o| !o.kept) else {
        let gone = "That subagent isn't outside Mixtape any more. Nothing changed.";
        return Ok(ChangeError::Refused(gone.to_owned()).into_response(&headers));
    };
    let answer = commit(
        &s,
        &headers,
        &form,
        subagent_ops::plan_keep(&s.sources.knowledge, &item),
    )
    .await;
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

#[derive(Template)]
#[template(path = "compare.html")]
struct ComparePage {
    page: Page,
    v: Compare,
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
        "/skills",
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
    Ok(Html(ComparePage { page, v }.render()?))
}
