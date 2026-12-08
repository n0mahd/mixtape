//! Deleting memory notes (single and bulk) as one git commit in the Knowledge repo
//! through [`crate::change`]. Pure planning lives in functions that take no axum or
//! `AppState` types; handlers only check the session/CSRF, call them and render.

use std::path::{Component, Path, PathBuf};

use askama::Template;
use axum::Json;
use axum::extract::{Form, Path as AxumPath, RawQuery, State};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::Catalog;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::{Scope, Slug};
use mixtape_fs::Sources;
use serde::{Deserialize, Serialize};

use crate::change::{self, Apply, ChangeError, Owner, Parsed, RepoChange};
use crate::edit::{wants_json, writer};
use crate::library::pct;
use crate::views::Page;
use crate::{AppError, AppState};

/// The most memory notes one bulk delete takes.
pub(crate) const MAX_BULK: usize = 500;

/// One validated store memory note to delete.
#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct DeleteTarget {
    pub name: String,
    /// Repo-relative path inside Knowledge (`memory/...`).
    pub file: String,
    pub scope: Scope,
}

/// Accepts only plain relative markdown paths under `memory/`, never index maps or `.git`.
#[must_use]
pub(crate) fn validate_memory_rel(rel: &str) -> bool {
    let p = Path::new(rel);
    let plain = p
        .components()
        .all(|c| matches!(c, Component::Normal(n) if n != ".git"));
    if !plain || !rel.starts_with("memory/") {
        return false;
    }
    if p.extension().is_none_or(|e| e != "md") {
        return false;
    }
    !matches!(
        p.file_name().and_then(|n| n.to_str()),
        Some("index.md" | "MEMORY.md") | None
    )
}

/// Validates and deduplicates repo-relative memory file paths against the current catalog.
///
/// # Errors
/// When empty, over [`MAX_BULK`], or naming anything that isn't a store memory note.
pub(crate) fn resolve_targets(
    catalog: &Catalog,
    files: &[String],
) -> Result<Vec<DeleteTarget>, String> {
    if files.is_empty() {
        return Err("Pick at least one note first.".to_owned());
    }
    if files.len() > MAX_BULK {
        return Err(format!("Mixtape deletes at most {MAX_BULK} notes at once."));
    }
    let mut out = Vec::with_capacity(files.len());
    for file in files {
        if !validate_memory_rel(file) {
            return Err(format!("{file} isn't a memory note in Mixtape."));
        }
        let Some(page) = catalog
            .memory
            .iter()
            .find(|m| m.in_store() && m.file == *file)
        else {
            return Err(format!("{file} isn't a memory note in Mixtape."));
        };
        if !out.iter().any(|t: &DeleteTarget| t.file == page.file) {
            out.push(DeleteTarget {
                name: page.name.clone(),
                file: page.file.clone(),
                scope: page.scope.clone(),
            });
        }
    }
    Ok(out)
}

/// Finds a single store memory note by `name` (and optional exact `file`).
///
/// # Errors
/// When the note isn't in the store catalog or isn't a valid memory path.
pub(crate) fn resolve_single(
    catalog: &Catalog,
    name: &str,
    file: &str,
) -> Result<DeleteTarget, String> {
    let page = if file.is_empty() {
        let mut matches = catalog
            .memory
            .iter()
            .filter(|m| m.in_store() && m.name == name);
        let first = matches
            .next()
            .ok_or_else(|| "That note isn't in Mixtape any more.".to_owned())?;
        if matches.next().is_some() {
            return Err(format!(
                "More than one note is named {name}; specify its file path."
            ));
        }
        first
    } else {
        catalog
            .memory
            .iter()
            .find(|m| m.in_store() && m.name == name && m.file == file)
            .ok_or_else(|| "That note isn't in Mixtape any more.".to_owned())?
    };
    if !validate_memory_rel(&page.file) {
        return Err("That note can't be deleted here.".to_owned());
    }
    Ok(DeleteTarget {
        name: page.name.clone(),
        file: page.file.clone(),
        scope: page.scope.clone(),
    })
}

/// Plans removing one or more memory files from Knowledge in a single git commit.
/// Pure of axum and `AppState`.
///
/// # Errors
/// When a file is missing on disk or is a symlink rather than a regular file.
pub(crate) fn plan_delete(
    sources: &Sources,
    targets: &[DeleteTarget],
) -> Result<(RepoChange, Apply), String> {
    if targets.is_empty() {
        return Err("Pick at least one note first.".to_owned());
    }
    let root = sources.knowledge.clone();
    let mut paths = Vec::with_capacity(targets.len());
    let mut rels = Vec::with_capacity(targets.len());
    for t in targets {
        if !validate_memory_rel(&t.file) {
            return Err(format!("{} isn't a memory note in Mixtape.", t.file));
        }
        let full = root.join(&t.file);
        match std::fs::symlink_metadata(&full) {
            Ok(m) if m.file_type().is_symlink() => {
                return Err(format!("{} is a link; delete it where it lives.", t.file));
            }
            Ok(m) if m.is_file() => {}
            _ => return Err(format!("{} isn't in Mixtape any more.", t.file)),
        }
        paths.push(PathBuf::from(&t.file));
        rels.push(t.file.clone());
    }
    let message = if targets.len() == 1 {
        format!("Delete memory {} in Mixtape", targets[0].name)
    } else {
        format!("Delete {} memory notes in Mixtape", targets.len())
    };
    let repo = RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths,
        message,
    };
    let apply: Apply = Box::new(move || {
        // Checked under the change's lock, before anything goes: a note git ignores has
        // no history, so its deletion could never be undone.
        let repo = mixtape_git::Repo::open(&root).map_err(|e| format!("{e}."))?;
        for rel in &rels {
            if repo
                .is_ignored(Path::new(rel))
                .map_err(|e| format!("{e}."))?
            {
                return Err(format!(
                    "{rel} isn't in git, so Mixtape couldn't undo deleting it; delete it by hand."
                ));
            }
        }
        for rel in &rels {
            mixtape_fs::library::remove_file(&root, rel).map_err(|e| format!("{e}."))?;
        }
        Ok(())
    });
    Ok((repo, apply))
}

/// Plans duplicating one store memory note in Knowledge under `new_name` in one git commit.
/// Pure of axum and `AppState`.
///
/// # Errors
/// When the source is missing/unreadable/a link, the destination already exists, or the
/// text holds a secret.
pub(crate) fn plan_duplicate(
    sources: &Sources,
    source: &DeleteTarget,
    new_name: &Slug,
) -> Result<(RepoChange, Apply, String), String> {
    if !validate_memory_rel(&source.file) {
        return Err(format!("{} isn't a memory note in Mixtape.", source.file));
    }
    if new_name.as_str().eq_ignore_ascii_case("index")
        || new_name.as_str().eq_ignore_ascii_case("memory")
    {
        return Err("That name is reserved for memory index files; pick another name.".to_owned());
    }
    let parent = Path::new(&source.file)
        .parent()
        .and_then(Path::to_str)
        .filter(|p| !p.is_empty())
        .unwrap_or("memory");
    let dest_rel = format!("{parent}/{new_name}.md");
    if !validate_memory_rel(&dest_rel) {
        return Err("That note name isn't valid here.".to_owned());
    }
    let root = sources.knowledge.clone();
    let src_full = root.join(&source.file);
    match std::fs::symlink_metadata(&src_full) {
        Ok(m) if m.file_type().is_symlink() => {
            return Err(format!(
                "{} is a link and can't be duplicated here.",
                source.file
            ));
        }
        Ok(m) if m.is_file() => {
            if m.len() > mixtape_fs::skill_files::MAX_FILE_BYTES {
                return Err(
                    "That note is larger than 256 KB and can't be duplicated here.".to_owned(),
                );
            }
        }
        _ => return Err(format!("{} isn't in Mixtape any more.", source.file)),
    }
    if std::fs::symlink_metadata(root.join(&dest_rel)).is_ok() {
        return Err(format!(
            "A note named {new_name} already exists here. Pick another name."
        ));
    }
    let bytes = std::fs::read(&src_full).map_err(|e| format!("Couldn't read note: {e}."))?;
    let raw =
        String::from_utf8(bytes).map_err(|_| "That note isn't valid UTF-8 text.".to_owned())?;
    if raw.contains('\0') {
        return Err("That note contains NUL bytes and can't be duplicated.".to_owned());
    }
    let updated = crate::views::rewrite_frontmatter_name(&raw, new_name.as_str());
    crate::change::no_secret("the note", &updated)?;
    let repo = RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(&dest_rel)],
        message: format!("Duplicate memory {} as {new_name} in Mixtape", source.name),
    };
    let dest_for_apply = dest_rel.clone();
    let dest_name = new_name.to_string();
    let apply: Apply = Box::new(move || {
        if std::fs::symlink_metadata(root.join(&dest_for_apply)).is_ok() {
            return Err(format!(
                "A note named {dest_name} already exists here. Pick another name."
            ));
        }
        mixtape_fs::library::write_file(&root, &dest_for_apply, updated.as_bytes())
            .map_err(|e| format!("{e}."))?;
        Ok(())
    });
    Ok((repo, apply, dest_rel))
}

/// A path back into `/memory`, never anywhere else.
pub(crate) fn safe_back(back: &str) -> String {
    let ok = back == "/memory" || back.starts_with("/memory?");
    let clean =
        !back.contains(['\\', '\r', '\n']) && !back.contains("://") && !back.starts_with("//");
    if ok && clean {
        back.to_owned()
    } else {
        "/memory".to_owned()
    }
}

fn plural(n: usize) -> String {
    if n == 1 {
        "1 note".to_owned()
    } else {
        format!("{n} notes")
    }
}

// ---------------------------------------------------------------- handlers

#[derive(Debug, Default, Deserialize)]
pub(crate) struct DeleteOneForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    file: String,
}

/// `POST /memory/{name}/delete`: deletes one store memory note in one commit.
pub(crate) async fn delete_one(
    State(s): State<AppState>,
    headers: HeaderMap,
    AxumPath(name): AxumPath<String>,
    Owner { body: Form(f), .. }: Owner<Form<DeleteOneForm>>,
) -> Response {
    s.invalidate().await;
    let snap = match s.snapshot().await {
        Ok(snap) => snap,
        Err(e) => return change::form_error(&headers, e),
    };
    let target = match resolve_single(&snap.catalog, &name, &f.file) {
        Ok(t) => t,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    let next = match &target.scope {
        Scope::Global => "/memory".to_owned(),
        Scope::Project(p) => format!("/memory?scope={p}"),
    };
    let (repo, apply) = match plan_delete(&s.sources, &[target]) {
        Ok(p) => p,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    match change::commit_change(&s, &headers, &f.csrf, vec![repo], apply).await {
        Ok(outcome) => change::respond(&s, &headers, &outcome, &next).await,
        Err(e) => e.into_response(&headers),
    }
}

#[derive(Debug, Default, Deserialize)]
pub(crate) struct DuplicateOneForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    file: String,
    #[serde(default)]
    new_name: String,
}

/// `POST /memory/{name}/duplicate`: duplicates one store memory note in one commit.
pub(crate) async fn duplicate_one(
    State(s): State<AppState>,
    headers: HeaderMap,
    AxumPath(name): AxumPath<String>,
    Owner { body: Form(f), .. }: Owner<Form<DuplicateOneForm>>,
) -> Response {
    s.invalidate().await;
    let snap = match s.snapshot().await {
        Ok(snap) => snap,
        Err(e) => return change::form_error(&headers, e),
    };
    let source = match resolve_single(&snap.catalog, &name, &f.file) {
        Ok(t) => t,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    let Ok(new_name) = Slug::new(f.new_name.trim()) else {
        return ChangeError::Refused(
            "Name it with lowercase letters, digits and single hyphens (at most 64).".to_owned(),
        )
        .into_response(&headers);
    };
    if snap.catalog.memory.iter().any(|m| {
        m.in_store() && m.scope == source.scope && m.name.eq_ignore_ascii_case(new_name.as_str())
    }) {
        return ChangeError::Refused(format!(
            "A memory note named {new_name} already exists. Pick another name."
        ))
        .into_response(&headers);
    }
    let next = match &source.scope {
        Scope::Global => format!("/memory/{}", pct(new_name.as_str())),
        Scope::Project(p) => format!("/memory/{}?scope={p}", pct(new_name.as_str())),
    };
    let (repo, apply, _) = match plan_duplicate(&s.sources, &source, &new_name) {
        Ok(p) => p,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    match change::commit_change(&s, &headers, &f.csrf, vec![repo], apply).await {
        Ok(outcome) => change::respond(&s, &headers, &outcome, &next).await,
        Err(e) => e.into_response(&headers),
    }
}

/// The bulk delete form's fields. Repeated `f` fields name the memory files, parsed by
/// hand because serde keeps only one value per field name.
#[derive(Debug, Default)]
pub(crate) struct Bulk {
    csrf: String,
    action: String,
    files: Vec<String>,
    back: String,
    confirmed: bool,
}

impl change::FormText for Bulk {
    fn parse(text: &str) -> Self {
        let mut b = Self::default();
        for (k, v) in form_urlencoded::parse(text.as_bytes()) {
            match k.as_ref() {
                "csrf" => b.csrf = v.into_owned(),
                "action" => b.action = v.into_owned(),
                "f" if b.files.len() <= MAX_BULK => b.files.push(v.into_owned()),
                "back" => b.back = v.into_owned(),
                "confirmed" => b.confirmed = v == "1",
                _ => {}
            }
        }
        b
    }
}

impl Bulk {
    fn confirm_url(&self) -> String {
        let mut q = form_urlencoded::Serializer::new(String::new());
        for f in &self.files {
            q.append_pair("f", f);
        }
        q.append_pair("back", &safe_back(&self.back));
        format!("/memory/confirm?{}", q.finish())
    }
}

#[derive(Serialize)]
struct Next {
    next: String,
    send: bool,
}

/// `POST /memory/bulk`: deletes chosen memory notes after confirmation.
pub(crate) async fn bulk(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        body: Parsed(b), ..
    }: Owner<Parsed<Bulk>>,
) -> Response {
    if b.action != "delete" {
        return change::form_error(&headers, AppError::Bad("Pick what to do first.".to_owned()));
    }
    s.invalidate().await;
    let snap = match s.snapshot().await {
        Ok(snap) => snap,
        Err(e) => return change::form_error(&headers, e),
    };
    let targets = match resolve_targets(&snap.catalog, &b.files) {
        Ok(t) => t,
        Err(msg) => return change::form_error(&headers, AppError::Bad(msg)),
    };
    if !b.confirmed {
        let next = b.confirm_url();
        return if wants_json(&headers) {
            Json(Next { next, send: false }).into_response()
        } else {
            Redirect::to(&next).into_response()
        };
    }
    let (repo, apply) = match plan_delete(&s.sources, &targets) {
        Ok(p) => p,
        Err(msg) => return ChangeError::Refused(msg).into_response(&headers),
    };
    let back = safe_back(&b.back);
    match change::commit_change(&s, &headers, &b.csrf, vec![repo], apply).await {
        Ok(outcome) => change::respond(&s, &headers, &outcome, &back).await,
        Err(ChangeError::Refused(msg)) if !wants_json(&headers) => {
            refused_page(&s, &headers, &msg, &back).await
        }
        Err(e) => e.into_response(&headers),
    }
}

#[derive(Template)]
#[template(path = "memory_confirm.html")]
struct MemoryConfirmPage {
    page: Page,
    targets: Vec<DeleteTarget>,
    error: String,
    button: String,
    back: String,
}

async fn refused_page(s: &AppState, headers: &HeaderMap, msg: &str, back: &str) -> Response {
    let Ok(snap) = s.snapshot().await else {
        return AppError::Internal.into_response();
    };
    let mut page = s.page(
        headers,
        "/memory",
        "Nothing changed",
        &snap,
        &Scope::Global,
        false,
    );
    page.back_href = Some(back.to_owned());
    let html = MemoryConfirmPage {
        page,
        targets: Vec::new(),
        error: msg.to_owned(),
        button: String::new(),
        back: back.to_owned(),
    }
    .render();
    match html {
        Ok(h) => (StatusCode::CONFLICT, Html(h)).into_response(),
        Err(_) => AppError::Internal.into_response(),
    }
}

/// `GET /memory/confirm`: lists the memory files about to be deleted before committing.
pub(crate) async fn confirm(
    State(s): State<AppState>,
    headers: HeaderMap,
    RawQuery(query): RawQuery,
) -> Result<Response, AppError> {
    let owner = writer(&s)?;
    let query = query.unwrap_or_default();
    if owner.auth.session(&headers).is_none() {
        let next = format!("/memory/confirm?{query}");
        return Ok(Redirect::to(&format!("/signin?next={}", pct(&next))).into_response());
    }
    let bulk = <Bulk as change::FormText>::parse(&query);
    let back = safe_back(&bulk.back);
    let snap = s.snapshot().await?;
    let targets = resolve_targets(&snap.catalog, &bulk.files).map_err(AppError::Bad)?;
    let count = plural(targets.len());
    let question = format!("Delete {count}?");
    let button = format!("Delete {count}");
    let mut page = s.page(&headers, "/memory", question, &snap, &Scope::Global, false);
    page.back_href = Some(back.clone());
    Ok(Html(
        MemoryConfirmPage {
            page,
            targets,
            error: String::new(),
            button,
            back,
        }
        .render()?,
    )
    .into_response())
}

change::csrf_field!(DeleteOneForm, DuplicateOneForm, Bulk);

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_core::catalog::{MemoryFrontmatter, MemoryPage};

    #[test]
    fn validates_only_plain_markdown_under_memory() {
        assert!(validate_memory_rel("memory/fact.md"));
        assert!(validate_memory_rel("memory/hosts/laptop/disk.md"));
        assert!(validate_memory_rel("memory/projects/shop/notes.md"));
        assert!(!validate_memory_rel("memory/index.md"));
        assert!(!validate_memory_rel("memory/MEMORY.md"));
        assert!(!validate_memory_rel("memory/projects/shop/MEMORY.md"));
        assert!(!validate_memory_rel("memory/../AGENTS.md"));
        assert!(!validate_memory_rel("skills/foo/SKILL.md"));
        assert!(!validate_memory_rel("memory/foo.txt"));
        assert!(!validate_memory_rel("memory/.git/config.md"));
    }

    #[test]
    fn safe_back_stays_on_memory() {
        assert_eq!(safe_back("/memory"), "/memory");
        assert_eq!(
            safe_back("/memory?host=laptop&kind=user"),
            "/memory?host=laptop&kind=user"
        );
        assert_eq!(safe_back("/skills"), "/memory");
        assert_eq!(safe_back("//evil.test/memory"), "/memory");
        assert_eq!(safe_back("/memory?x=https://evil"), "/memory");
    }

    #[test]
    fn resolve_targets_dedups_and_rejects_unknown() {
        let mut cat = Catalog::default();
        let mut a = MemoryPage::new(
            "alpha".into(),
            "~/Knowledge/memory/alpha.md".into(),
            MemoryFrontmatter::default(),
            "body",
        );
        a.file = "memory/alpha.md".into();
        cat.memory.push(a);

        let got =
            resolve_targets(&cat, &["memory/alpha.md".into(), "memory/alpha.md".into()]).unwrap();
        assert_eq!(got.len(), 1);
        assert_eq!(got[0].name, "alpha");

        assert!(resolve_targets(&cat, &[]).is_err());
        assert!(resolve_targets(&cat, &["memory/missing.md".into()]).is_err());
        assert!(resolve_targets(&cat, &["AGENTS.md".into()]).is_err());
    }

    #[test]
    fn plan_duplicate_copies_note_rewrites_name_and_refuses_conflicts_or_secrets() {
        let dir = tempfile::tempdir().unwrap();
        let knowledge = dir.path().join("knowledge");
        std::fs::create_dir_all(knowledge.join("memory/hosts/laptop")).unwrap();
        std::fs::write(
            knowledge.join("memory/hosts/laptop/disk.md"),
            "---\nname: disk\ndescription: \"Disk space\"\nmetadata:\n  type: reference\n  host: laptop\n---\n\nKeep 20% free.\n",
        )
        .unwrap();
        let sources = Sources {
            knowledge: knowledge.clone(),
            public_skills: None,
            projects: Vec::new(),
            home: dir.path().to_path_buf(),
        };
        let target = DeleteTarget {
            name: "disk".to_owned(),
            file: "memory/hosts/laptop/disk.md".to_owned(),
            scope: Scope::Global,
        };
        // Reserved names refused.
        assert!(plan_duplicate(&sources, &target, &Slug::new("index").unwrap()).is_err());
        assert!(plan_duplicate(&sources, &target, &Slug::new("memory").unwrap()).is_err());

        // Valid duplicate writes sibling file with updated frontmatter name.
        let (repo, apply, dest_rel) =
            plan_duplicate(&sources, &target, &Slug::new("disk-copy").unwrap()).unwrap();
        assert_eq!(dest_rel, "memory/hosts/laptop/disk-copy.md");
        assert_eq!(repo.paths, vec![PathBuf::from(&dest_rel)]);
        apply().unwrap();
        let written = std::fs::read_to_string(knowledge.join(&dest_rel)).unwrap();
        assert!(written.contains("name: disk-copy\n"), "{written}");
        assert!(written.contains("Keep 20% free.\n"), "{written}");

        // Existing target refused.
        assert!(plan_duplicate(&sources, &target, &Slug::new("disk-copy").unwrap()).is_err());

        // Secret-bearing note refused.
        std::fs::write(
            knowledge.join("memory/secret.md"),
            "---\nname: secret\n---\n\nOPENAI_API_KEY=sk-proj-1234567890abcdefghijklmnop\n",
        )
        .unwrap();
        let secret_target = DeleteTarget {
            name: "secret".to_owned(),
            file: "memory/secret.md".to_owned(),
            scope: Scope::Global,
        };
        assert!(
            plan_duplicate(&sources, &secret_target, &Slug::new("secret-copy").unwrap()).is_err()
        );
    }
}
