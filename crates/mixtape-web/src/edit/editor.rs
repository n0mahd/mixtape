//! Text editor and markdown preview for skills, memory notes, and instruction files.

use std::path::PathBuf;
use std::sync::Arc;

use askama::Template;
use axum::extract::{Form, Path, Query, State};
use axum::http::{HeaderMap, StatusCode, header};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::{EditTarget, RepoKind};
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::edit::{EditError, Located};
use serde::Deserialize;

use super::{Settings, forbidden, wants_json, writer};
use crate::auth;
use crate::change::{Apply, ChangeError, Owner, RepoChange};
use crate::views::Page;
use crate::{AppError, AppState};

#[derive(Template)]
#[template(path = "edit.html")]
pub(crate) struct EditPage {
    pub(crate) page: Page,
    pub(crate) shown: String,
    pub(crate) text: String,
    pub(crate) base: String,
    pub(crate) back: String,
    pub(crate) error: String,
    pub(crate) note: String,
    /// Saving also sends the change (the page's script asks for the passkey).
    pub(crate) send_on_save: bool,
    /// Whether to offer the Edit / Preview toggle for rendered markdown.
    pub(crate) preview: bool,
}

/// Where an edit's form lives and where to go after saving.
struct Item {
    target: EditTarget,
    title: String,
    section: &'static str,
    view: String,
    edit: String,
    label: String,
}

fn skill_item(home: &str, name: &str, snap_projects: &[Slug]) -> Option<Item> {
    let slug = Slug::new(name).ok()?;
    let home_kind = match home {
        "private" => SkillHome::Private,
        "public" => SkillHome::Public,
        p => SkillHome::Project(snap_projects.iter().find(|s| s.as_str() == p)?.clone()),
    };
    Some(Item {
        target: EditTarget::Skill {
            home: home_kind,
            name: slug,
        },
        title: name.to_owned(),
        section: "/skills",
        view: format!("/skills/{home}/{name}"),
        edit: format!("/skills/{home}/{name}/edit"),
        label: format!("skill {name}"),
    })
}

/// A store memory note (global or project-scoped), found by name and scope in the catalog.
fn memory_item(
    catalog: &mixtape_core::catalog::Catalog,
    name: &str,
    scope_raw: &str,
) -> Option<Item> {
    let page = catalog.memory.iter().find(|m| {
        if !m.in_store() || m.name != name || !crate::memory_ops::validate_memory_rel(&m.file) {
            return false;
        }
        if scope_raw.is_empty() || scope_raw == "global" {
            m.scope == Scope::Global
        } else {
            matches!(&m.scope, Scope::Project(p) if p.as_str() == scope_raw)
        }
    })?;
    let name_pct = crate::library::pct(name);
    let (view, edit) = match &page.scope {
        Scope::Global => (
            format!("/memory/{name_pct}"),
            format!("/memory/{name_pct}/edit"),
        ),
        Scope::Project(p) => (
            format!("/memory/{name_pct}?scope={p}"),
            format!("/memory/{name_pct}/edit?scope={p}"),
        ),
    };
    Some(Item {
        target: EditTarget::Memory {
            name: name.to_owned(),
            file: page.file.clone(),
        },
        title: name.to_owned(),
        section: "/memory",
        view,
        edit,
        label: format!("memory {name}"),
    })
}

fn instruction_item(scope: &str, file: &str, projects: &[Slug]) -> Option<Item> {
    let scope_v = if scope == "global" {
        Scope::Global
    } else {
        Scope::Project(projects.iter().find(|s| s.as_str() == scope)?.clone())
    };
    Some(Item {
        target: EditTarget::Instructions {
            scope: scope_v,
            file: file.to_owned(),
        },
        title: if scope == "global" {
            format!("Global {file}")
        } else {
            format!("{scope} · {file}")
        },
        section: "/instructions",
        view: format!("/instructions/{scope}/{file}"),
        edit: format!("/instructions/{scope}/{file}/edit"),
        label: format!(
            "{} {file}",
            if scope == "global" { "global" } else { scope }
        ),
    })
}

fn projects(s: &AppState) -> Vec<Slug> {
    s.sources.projects.iter().map(|p| p.name.clone()).collect()
}

pub(crate) fn note_for(kind: &RepoKind, settings: &Settings) -> String {
    match kind {
        RepoKind::PublicSkills => "Saving commits to the public skills repo. Mixtape never pushes it: check it for private details, then push by hand.".to_owned(),
        RepoKind::Project(p) => format!("Saving commits to {p}'s main branch{}.", if kind.may_push(settings.push_after_save) { " and pushes it, which may deploy it" } else { "" }),
        RepoKind::Knowledge => "Saving commits to the knowledge repo and syncs it to your machines.".to_owned(),
    }
}

async fn show_edit(s: &AppState, headers: &HeaderMap, item: Item) -> Result<Response, AppError> {
    let w = writer(s)?;
    if w.auth.session(headers).is_none() {
        return Ok(Redirect::to(&auth::signin_href(&item.edit)).into_response());
    }
    let sources = Arc::clone(&s.sources);
    let target = item.target.clone();
    let loaded = tokio::task::spawn_blocking(move || {
        let located = mixtape_fs::edit::locate(&sources, &target).ok_or(EditError::NotFound)?;
        let text = mixtape_fs::edit::read_raw(&located)?;
        Ok::<_, EditError>((located, text))
    })
    .await
    .map_err(|_| AppError::Internal)?;
    let (located, text) = match loaded {
        Ok(v) => v,
        Err(EditError::NotFound) => return Err(AppError::NotFound),
        Err(e) => return Err(AppError::Bad(e.to_string())),
    };
    render_edit(
        s,
        headers,
        &item,
        &located,
        &text,
        &mixtape_fs::edit::content_hash(&text),
        String::new(),
    )
    .await
}

async fn render_edit(
    s: &AppState,
    headers: &HeaderMap,
    item: &Item,
    located: &Located,
    text: &str,
    base: &str,
    error: String,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    let frame = s.frame().await?;
    let page = s.page_frame(
        headers,
        item.section,
        format!("Edit {}", item.title),
        &frame,
    );
    let settings = w.settings();
    let note = note_for(&located.kind, &settings);
    let send_on_save = located.kind == RepoKind::Knowledge;
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    Ok((
        status,
        Html(
            EditPage {
                page,
                shown: located.shown.clone(),
                text: text.to_owned(),
                base: base.to_owned(),
                back: item.view.clone(),
                error,
                note,
                send_on_save,
                preview: true,
            }
            .render()?,
        ),
    )
        .into_response())
}

#[derive(Deserialize)]
pub struct EditForm {
    #[serde(default)]
    pub(crate) csrf: String,
    #[serde(default)]
    pub(crate) base: String,
    #[serde(default)]
    pub(crate) text: String,
}

/// Saves the editor's text as one commit through the one commit pipeline
/// ([`crate::change::commit_change`]): the git lock, `main` for projects, a clean file,
/// the file put back if the commit fails. The item is located first, so a refusal shows
/// the editor again with the owner's text; the text is written under the lock only if
/// the file still holds what the editor loaded (`base`).
async fn save(
    s: &AppState,
    headers: &HeaderMap,
    item: Item,
    form: EditForm,
) -> Result<Response, AppError> {
    let w = writer(s)?;
    if !w.authorised(headers, &form.csrf) {
        tracing::warn!(
            "save refused: origin {:?}, signed in {}",
            headers.get(header::ORIGIN),
            w.auth.session(headers).is_some()
        );
        if wants_json(headers) {
            return Ok(ChangeError::Refused(
                "Your session ended. Sign in again in another tab; your text is still here, not saved."
                    .to_owned(),
            )
            .into_response(headers));
        }
        return Ok(forbidden(
            "Your session ended. Sign in again; your text wasn't saved.\n",
        ));
    }
    let sources = Arc::clone(&s.sources);
    let target = item.target.clone();
    let located = tokio::task::spawn_blocking(move || mixtape_fs::edit::locate(&sources, &target))
        .await
        .map_err(|_| AppError::Internal)?;
    let Some(located) = located else {
        s.invalidate().await;
        let msg = "That item no longer exists.".to_owned();
        if wants_json(headers) {
            return Ok(ChangeError::Refused(msg).into_response(headers));
        }
        return Err(AppError::Bad(msg));
    };
    let refused = async |msg: String| {
        // The page script shows the reason in place, with the text still in the editor;
        // answering it with a page would make it post the form again.
        if wants_json(headers) {
            return Ok(ChangeError::Refused(msg).into_response(headers));
        }
        render_edit(s, headers, &item, &located, &form.text, &form.base, msg).await
    };
    let prepared = match mixtape_core::catalog::edit::prepare(&form.text, located.markdown) {
        Ok(p) => p,
        Err(e) => return refused(e.to_string()).await,
    };
    if let Err(msg) = crate::change::no_secret(&located.rel, &prepared) {
        return refused(msg).await;
    }
    let repos = vec![RepoChange {
        kind: located.kind.clone(),
        root: located.root.clone(),
        paths: vec![PathBuf::from(&located.rel)],
        message: format!("Edit {} in Mixtape", item.label),
    }];
    let (file, base) = (located.clone(), form.base.clone());
    let apply: Apply = Box::new(move || {
        match mixtape_fs::edit::write_if_unchanged(&file, &base, &prepared) {
            Ok(()) => Ok(()),
            Err(EditError::Changed) => Err(
                "The file changed since you opened it. Your text is below; copy what you need and reload."
                    .to_owned(),
            ),
            Err(e) => Err(e.to_string()),
        }
    });
    match crate::change::commit_change(s, headers, &form.csrf, repos, apply).await {
        // A full page that follows a save shows the update stored, so it waits for
        // background sync's round before answering.
        Ok(outcome) => Ok(crate::change::respond_settled(s, headers, &outcome, &item.view).await),
        Err(ChangeError::Refused(msg)) => refused(msg).await,
        Err(e) => Ok(e.into_response(headers)),
    }
}

pub(crate) async fn edit_skill(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let item = skill_item(&home, &name, &projects(&s)).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_skill(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let item = skill_item(&home, &name, &projects(&s)).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct ScopeQuery {
    #[serde(default)]
    scope: String,
}

pub(crate) async fn edit_memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ScopeQuery>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let item = memory_item(&catalog, &name, &q.scope).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_memory(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Query(q): Query<ScopeQuery>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let item = memory_item(&catalog, &name, &q.scope).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

pub(crate) async fn edit_instructions(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, file)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let item = instruction_item(&scope, &file, &projects(&s)).ok_or(AppError::NotFound)?;
    show_edit(&s, &headers, item).await
}

pub(crate) async fn save_instructions(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((scope, file)): Path<(String, String)>,
    Form(f): Form<EditForm>,
) -> Result<Response, AppError> {
    let item = instruction_item(&scope, &file, &projects(&s)).ok_or(AppError::NotFound)?;
    save(&s, &headers, item, f).await
}

crate::change::csrf_form! {
    pub struct PreviewForm {
        #[serde(default)]
        text: String,
    }
}

/// `POST /preview/markdown`: renders markdown from an open editor as sanitised HTML.
/// Authenticated and CSRF-checked via [`Owner`]; never writes anything.
pub(crate) async fn preview_markdown(
    State(s): State<AppState>,
    Owner { body: Form(f), .. }: Owner<Form<PreviewForm>>,
) -> Result<Response, AppError> {
    let catalog = s.catalog().await?;
    let names: std::collections::HashSet<&str> =
        catalog.memory.iter().map(|m| m.name.as_str()).collect();
    let rendered = crate::markdown::render_preview(&f.text, &names);
    let html = if rendered.is_empty() {
        r#"<p class="empty">Nothing to preview yet.</p>"#.to_owned()
    } else {
        rendered
    };
    let mut res = Html(html).into_response();
    res.extensions_mut().insert(crate::compress::NoCompress);
    Ok(res)
}
