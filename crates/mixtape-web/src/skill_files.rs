//! Editing, adding, renaming and deleting a skill's other files (`SKILL.md` keeps its own
//! editor in `edit`). The rules live in `mixtape_fs::skill_files`; every change is one
//! commit through `change` (session and CSRF first, the git lock, `main` for projects,
//! the bytes put back on failure). These handlers only find the skill, ask, and answer.
//!
//! Add and rename are two steps: a plain form, then a confirmation page carrying the same
//! fields with `confirmed=1`. Delete goes straight to its confirmation. The confirmation
//! and the editor carry `data-send-on-save`, so refusals show in place and a knowledge
//! change is sent with the same tap.

use std::path::PathBuf;

use askama::Template;
use axum::extract::{Form, Path, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::skill_files::{self as files, FileError, SKILL_MD};
use serde::Deserialize;

use crate::change::{self, Apply, ChangeError, Owner, RepoChange};
use crate::edit::{EditForm, note_for, wants_json, writer};
use crate::library::pct;
use crate::library_pages::{is_script, parse_home, pct_path};
use crate::views::Page;
use crate::{AppError, AppState, auth};

/// A skill named in a URL, found in the store.
struct At {
    name: Slug,
    /// `home` as in URLs: `private`, `public` or the project.
    home: String,
    kind: RepoKind,
    root: PathBuf,
    /// The skill's folder inside `root`.
    folder: String,
    /// The folder as the owner sees it (`~/Knowledge/skills/pdf`).
    shown: String,
    /// Its `SKILL.md` declares hooks, so a change in its folder shows on the check before
    /// sending (`review::skill_change`, the one rule for that).
    hooks: bool,
    /// The files the catalog found executable.
    executables: Vec<String>,
}

impl At {
    fn href(&self) -> String {
        format!("/skills/{}/{}", pct(&self.home), pct(self.name.as_str()))
    }

    fn file_href(&self, rel: &str) -> String {
        format!("{}/files/{}", self.href(), pct_path(rel))
    }

    fn script(&self, rel: &str) -> bool {
        is_script(rel) || self.executables.iter().any(|e| e == rel)
    }
}

fn kind_of(home: &SkillHome) -> RepoKind {
    match home {
        SkillHome::Private => RepoKind::Knowledge,
        SkillHome::Public => RepoKind::PublicSkills,
        SkillHome::Project(p) => RepoKind::Project(p.clone()),
    }
}

async fn find(s: &AppState, home: &str, name: &str) -> Result<At, AppError> {
    let snap = s.snapshot().await?;
    let home_v = parse_home(s, home).ok_or(AppError::NotFound)?;
    let skill = snap
        .catalog
        .skills
        .iter()
        .find(|x| x.home == home_v && x.name.as_str() == name)
        .ok_or(AppError::NotFound)?;
    let (root, folder) =
        mixtape_fs::skill_folder::locate(&s.sources, &skill.home, skill.name.as_str())
            .ok_or(AppError::NotFound)?;
    let (r, f) = (root.clone(), folder.clone());
    let hooks = tokio::task::spawn_blocking(move || {
        files::read_text(&r, &f, SKILL_MD)
            .ok()
            .and_then(|o| crate::review::frontmatter_hooks(&o.text))
            .is_some()
    })
    .await
    .map_err(|_| AppError::Internal)?;
    Ok(At {
        name: skill.name.clone(),
        home: home.to_owned(),
        kind: kind_of(&skill.home),
        shown: s.sources.display(&root.join(&folder)),
        root,
        folder,
        hooks,
        executables: skill.executables.clone(),
    })
}

/// A file error as the owner's sentence.
fn say(e: &FileError) -> String {
    format!("{e}.")
}

/// Signed out: the sign-in page, back here after.
fn needs_session(
    s: &AppState,
    headers: &HeaderMap,
    here: &str,
) -> Result<Option<Response>, AppError> {
    let w = writer(s)?;
    Ok(w.auth
        .session(headers)
        .is_none()
        .then(|| Redirect::to(&auth::signin_href(here)).into_response()))
}

/// The line that says where the change commits, plus what the owner should know.
fn notes(s: &AppState, at: &At, rel: &str) -> (String, bool, Vec<String>) {
    let settings = s.writer.as_ref().map_or_default(|w| w.settings());
    let note = note_for(&at.kind, &settings);
    let send = at.kind == RepoKind::Knowledge;
    let mut extra = Vec::new();
    // Project skills aren't carried in updates, so only store skills are checked there.
    if at.hooks && matches!(at.kind, RepoKind::Knowledge | RepoKind::PublicSkills) {
        extra.push(
            "This skill declares hooks, so this change is shown in full on the check before sending, before it reaches your machines."
                .to_owned(),
        );
    }
    if !rel.is_empty() && at.script(rel) {
        extra
            .push("A script: an agent using this skill may run it; Mixtape never does.".to_owned());
    }
    (note, send, extra)
}

// ---------------------------------------------------------------- editor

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
    preview: bool,
}

#[allow(clippy::too_many_arguments)]
async fn render_editor(
    s: &AppState,
    headers: &HeaderMap,
    at: &At,
    rel: &str,
    text: &str,
    base: &str,
    error: String,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let mut page = s.page(
        headers,
        "/skills",
        format!("Edit {}", rel.rsplit('/').next().unwrap_or(rel)),
        &snap,
        &Scope::Global,
        false,
    );
    page.back_href = Some(at.file_href(rel));
    let (note, send_on_save, extra) = notes(s, at, rel);
    let note = if extra.is_empty() {
        note
    } else {
        format!("{} {note}", extra.join(" "))
    };
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    let preview = std::path::Path::new(rel)
        .extension()
        .is_some_and(|ext| ext.eq_ignore_ascii_case("md") || ext.eq_ignore_ascii_case("markdown"));
    let html = EditPage {
        page,
        shown: format!("{}/{rel}", at.shown),
        text: text.to_owned(),
        base: base.to_owned(),
        back: at.file_href(rel),
        error,
        note,
        send_on_save,
        preview,
    }
    .render()?;
    Ok((status, Html(html)).into_response())
}

/// GET /skills/{home}/{name}/edit/{*path}: the editor for one text file of a skill.
pub(crate) async fn edit_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name, rel)): Path<(String, String, String)>,
) -> Result<Response, AppError> {
    let here = format!(
        "/skills/{}/{}/edit/{}",
        pct(&home),
        pct(&name),
        pct_path(&rel)
    );
    if let Some(r) = needs_session(&s, &headers, &here)? {
        return Ok(r);
    }
    if rel == SKILL_MD {
        return Ok(
            Redirect::to(&format!("/skills/{}/{}/edit", pct(&home), pct(&name))).into_response(),
        );
    }
    let at = find(&s, &home, &name).await?;
    let (root, folder, file) = (at.root.clone(), at.folder.clone(), rel.clone());
    let opened = tokio::task::spawn_blocking(move || files::read_text(&root, &folder, &file))
        .await
        .map_err(|_| AppError::Internal)?;
    match opened {
        Ok(o) => render_editor(&s, &headers, &at, &rel, &o.text, &o.hash, String::new()).await,
        Err(FileError::Missing(_)) => Err(AppError::NotFound),
        Err(e) => Err(AppError::Bad(say(&e))),
    }
}

/// POST /skills/{home}/{name}/edit/{*path}: saves the file as one commit, if it still is
/// what the editor opened. The same text commits nothing.
pub(crate) async fn save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name, rel)): Path<(String, String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<EditForm>>,
) -> Response {
    let at = match find(&s, &home, &name).await {
        Ok(at) => at,
        Err(e) => return change::form_error(&headers, e),
    };
    let refused = |msg: String| ChangeError::Refused(msg);
    let result = async {
        if rel == SKILL_MD {
            return Err(refused("SKILL.md has its own editor.".to_owned()));
        }
        let text = mixtape_core::catalog::edit::prepare(&f.text, false)
            .map_err(|e| refused(format!("The file can't be saved: {e}.")))?;
        files::check_path(&rel).map_err(|e| refused(say(&e)))?;
        change::no_secret(&rel, &text).map_err(refused)?;
        let (root, folder, file, base) = (
            at.root.clone(),
            at.folder.clone(),
            rel.clone(),
            f.base.clone(),
        );
        let apply: Apply =
            Box::new(move || files::save(&root, &folder, &file, &text, &base).map_err(|e| say(&e)));
        change::commit_change(
            &s,
            &headers,
            &f.csrf,
            vec![RepoChange {
                kind: at.kind.clone(),
                root: at.root.clone(),
                paths: files::touched(&at.folder, &[&rel]),
                message: format!("Edit {}/{rel} in Mixtape", at.name),
            }],
            apply,
        )
        .await
    }
    .await;
    match result {
        Ok(outcome) => change::respond(&s, &headers, &outcome, &at.href()).await,
        Err(ChangeError::Refused(msg)) if !wants_json(&headers) => {
            render_editor(&s, &headers, &at, &rel, &f.text, &f.base, msg)
                .await
                .unwrap_or_else(IntoResponse::into_response)
        }
        Err(e) => e.into_response(&headers),
    }
}

// ---------------------------------------------------------------- add, rename, delete

#[derive(Clone, Copy, PartialEq, Eq)]
enum Op {
    Add,
    Rename,
    Delete,
}

impl Op {
    fn parse(s: &str) -> Option<Self> {
        match s {
            "add" => Some(Self::Add),
            "rename" => Some(Self::Rename),
            "delete" => Some(Self::Delete),
            _ => None,
        }
    }

    const fn key(self) -> &'static str {
        match self {
            Self::Add => "add",
            Self::Rename => "rename",
            Self::Delete => "delete",
        }
    }
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct ChangeForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    op: String,
    #[serde(default)]
    path: String,
    #[serde(default)]
    to: String,
    #[serde(default)]
    text: String,
    #[serde(default)]
    confirmed: String,
}

#[derive(Template)]
#[template(path = "skill_file_change.html")]
struct ChangePage {
    page: Page,
    /// `form` (add and rename ask for a path) or `confirm`.
    stage: &'static str,
    op: &'static str,
    action: String,
    cancel: String,
    folder: String,
    path: String,
    to: String,
    text: String,
    lines: Vec<String>,
    notes: Vec<String>,
    note: String,
    button: String,
    danger: bool,
    error: String,
    /// The change can't be made at all (SKILL.md, a link, a missing file): only the
    /// reason and a way back show.
    blocked: bool,
}

struct Asked {
    op: Op,
    path: String,
    to: String,
    text: String,
}

/// Checks the request against the folder as it is now, without writing. Returns whether
/// the file is executable (rename keeps it so).
async fn check(at: &At, asked: &Asked) -> Result<bool, String> {
    let (root, folder) = (at.root.clone(), at.folder.clone());
    let (op, path, to, text) = (
        asked.op,
        asked.path.clone(),
        asked.to.clone(),
        asked.text.clone(),
    );
    tokio::task::spawn_blocking(move || match op {
        Op::Add => files::check_add(&root, &folder, &path, &text).map(|()| false),
        Op::Rename => files::check_rename(&root, &folder, &path, &to),
        Op::Delete => files::check_delete(&root, &folder, &path).map(|()| false),
    })
    .await
    .map_err(|_| "The check stopped unexpectedly.".to_owned())?
    .map_err(|e| say(&e))
}

fn lines_for(at: &At, asked: &Asked, executable: bool) -> (Vec<String>, String, bool) {
    let f = &at.shown;
    match asked.op {
        Op::Add => {
            let n = asked.text.lines().count();
            (
                vec![
                    format!("Add {f}/{}", asked.path),
                    format!(
                        "{n} {} · not executable",
                        if n == 1 { "line" } else { "lines" }
                    ),
                ],
                "Add file".to_owned(),
                false,
            )
        }
        Op::Rename => {
            let mut lines = vec![format!("{f}/{}", asked.path), format!("→ {f}/{}", asked.to)];
            if executable {
                lines.push("It stays executable.".to_owned());
            }
            (lines, "Rename".to_owned(), false)
        }
        Op::Delete => (
            vec![format!("Delete {f}/{}", asked.path)],
            "Delete file".to_owned(),
            true,
        ),
    }
}

#[allow(clippy::too_many_arguments)]
async fn render_change(
    s: &AppState,
    headers: &HeaderMap,
    at: &At,
    asked: &Asked,
    stage: &'static str,
    executable: bool,
    error: String,
    blocked: bool,
) -> Result<Response, AppError> {
    let snap = s.snapshot().await?;
    let leaf = |p: &str| p.rsplit('/').next().unwrap_or(p).to_owned();
    let title = match (asked.op, stage) {
        (Op::Add, "form") => format!("Add a file to {}", at.name),
        (Op::Add, _) => format!("Add {}?", leaf(&asked.path)),
        (Op::Rename, "form") => format!("Rename {}", leaf(&asked.path)),
        (Op::Rename, _) => format!("Rename {}?", leaf(&asked.path)),
        (Op::Delete, _) => format!("Delete {}?", leaf(&asked.path)),
    };
    let mut page = s.page(headers, "/skills", title, &snap, &Scope::Global, false);
    let (note, _, notes) = notes(s, at, &asked.path);
    let (lines, button, danger) = lines_for(at, asked, executable);
    let cancel = match asked.op {
        Op::Add => at.href(),
        _ if asked.path.is_empty() => at.href(),
        _ => at.file_href(&asked.path),
    };
    page.back_href = Some(cancel.clone());
    let status = if error.is_empty() {
        StatusCode::OK
    } else {
        StatusCode::CONFLICT
    };
    let html = ChangePage {
        page,
        stage,
        op: asked.op.key(),
        action: format!("{}/files", at.href()),
        cancel,
        folder: at.shown.clone(),
        path: asked.path.clone(),
        to: asked.to.clone(),
        text: asked.text.clone(),
        lines,
        notes,
        note,
        button,
        danger,
        blocked: blocked && !error.is_empty(),
        error,
    }
    .render()?;
    Ok((status, Html(html)).into_response())
}

async fn show(
    s: &AppState,
    headers: &HeaderMap,
    home: &str,
    name: &str,
    asked: Asked,
    here: &str,
) -> Result<Response, AppError> {
    if let Some(r) = needs_session(s, headers, here)? {
        return Ok(r);
    }
    let at = find(s, home, name).await?;
    match asked.op {
        Op::Add => {
            render_change(s, headers, &at, &asked, "form", false, String::new(), false).await
        }
        Op::Rename | Op::Delete => {
            // Refused before the owner types anything: SKILL.md, a link, a missing file.
            let first = Asked {
                op: Op::Delete,
                path: asked.path.clone(),
                to: String::new(),
                text: String::new(),
            };
            let error = check(&at, &first).await.err().unwrap_or_default();
            let stage = if asked.op == Op::Rename && error.is_empty() {
                "form"
            } else {
                "confirm"
            };
            render_change(s, headers, &at, &asked, stage, false, error, true).await
        }
    }
}

/// GET /skills/{home}/{name}/add: the path and text of a new file.
pub(crate) async fn add_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
) -> Result<Response, AppError> {
    let here = format!("/skills/{}/{}/add", pct(&home), pct(&name));
    let asked = Asked {
        op: Op::Add,
        path: String::new(),
        to: String::new(),
        text: String::new(),
    };
    show(&s, &headers, &home, &name, asked, &here).await
}

/// GET /skills/{home}/{name}/rename/{*path}: the new path for a file.
pub(crate) async fn rename_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name, rel)): Path<(String, String, String)>,
) -> Result<Response, AppError> {
    let here = format!(
        "/skills/{}/{}/rename/{}",
        pct(&home),
        pct(&name),
        pct_path(&rel)
    );
    let asked = Asked {
        op: Op::Rename,
        to: rel.clone(),
        path: rel,
        text: String::new(),
    };
    show(&s, &headers, &home, &name, asked, &here).await
}

/// GET /skills/{home}/{name}/delete/{*path}: what deleting the file does, before it does.
pub(crate) async fn delete_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name, rel)): Path<(String, String, String)>,
) -> Result<Response, AppError> {
    let here = format!(
        "/skills/{}/{}/delete/{}",
        pct(&home),
        pct(&name),
        pct_path(&rel)
    );
    let asked = Asked {
        op: Op::Delete,
        path: rel,
        to: String::new(),
        text: String::new(),
    };
    show(&s, &headers, &home, &name, asked, &here).await
}

/// POST /skills/{home}/{name}/files: add, rename or delete one file. Without
/// `confirmed=1` it checks and answers with the confirmation page; with it, it makes the
/// change as one commit and goes back to the skill.
pub(crate) async fn change_files(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((home, name)): Path<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<ChangeForm>>,
) -> Response {
    let Some(op) = Op::parse(&f.op) else {
        return change::form_error(
            &headers,
            AppError::Bad("Choose whether to add, rename, or delete a file.".to_owned()),
        );
    };
    let at = match find(&s, &home, &name).await {
        Ok(at) => at,
        Err(e) => return change::form_error(&headers, e),
    };
    // Text as the editor saves it: LF line ends, one newline at the end.
    let text = if op == Op::Add {
        match mixtape_core::catalog::edit::prepare(&f.text, false)
            .map_err(|e| format!("The file can't be added: {e}."))
            .and_then(|t| change::no_secret(f.path.trim(), &t).map(|()| t))
        {
            Ok(t) => t,
            Err(msg) => return refuse(&s, &headers, &at, &f, op, msg).await,
        }
    } else {
        String::new()
    };
    let asked = Asked {
        op,
        path: f.path.trim().to_owned(),
        to: f.to.trim().to_owned(),
        text,
    };
    let executable = match check(&at, &asked).await {
        Ok(x) => x,
        Err(msg) => return refuse(&s, &headers, &at, &f, op, msg).await,
    };
    if f.confirmed != "1" {
        return render_change(
            &s,
            &headers,
            &at,
            &asked,
            "confirm",
            executable,
            String::new(),
            false,
        )
        .await
        .unwrap_or_else(IntoResponse::into_response);
    }
    let (root, folder) = (at.root.clone(), at.folder.clone());
    let (path, to, text) = (asked.path.clone(), asked.to.clone(), asked.text.clone());
    let (paths, message) = match op {
        Op::Add => (
            files::touched(&folder, &[&path]),
            format!("Add {}/{path} in Mixtape", at.name),
        ),
        Op::Rename => (
            files::touched(&folder, &[&path, &to]),
            format!("Rename {}/{path} to {to} in Mixtape", at.name),
        ),
        Op::Delete => (
            files::touched(&folder, &[&path]),
            format!("Delete {}/{path} in Mixtape", at.name),
        ),
    };
    let apply: Apply = Box::new(move || {
        match op {
            Op::Add => files::add(&root, &folder, &path, &text),
            Op::Rename => files::rename(&root, &folder, &path, &to),
            Op::Delete => files::delete(&root, &folder, &path),
        }
        .map_err(|e| say(&e))
    });
    let repos = vec![RepoChange {
        kind: at.kind.clone(),
        root: at.root.clone(),
        paths,
        message,
    }];
    match change::commit_change(&s, &headers, &f.csrf, repos, apply).await {
        Ok(outcome) => change::respond(&s, &headers, &outcome, &at.href()).await,
        Err(ChangeError::Refused(msg)) => refuse(&s, &headers, &at, &f, op, msg).await,
        Err(e) => e.into_response(&headers),
    }
}

/// A refused add, rename or delete: JSON `{error}` for the page script, else the page it
/// came from again with the reason (the owner's text kept).
async fn refuse(
    s: &AppState,
    headers: &HeaderMap,
    at: &At,
    f: &ChangeForm,
    op: Op,
    msg: String,
) -> Response {
    if wants_json(headers) {
        return ChangeError::Refused(msg).into_response(headers);
    }
    let stage = if op == Op::Delete || f.confirmed == "1" {
        "confirm"
    } else {
        "form"
    };
    let asked = Asked {
        op,
        path: f.path.clone(),
        to: f.to.clone(),
        text: f.text.clone(),
    };
    render_change(s, headers, at, &asked, stage, false, msg, false)
        .await
        .unwrap_or_else(IntoResponse::into_response)
}

change::csrf_field!(EditForm, ChangeForm);
