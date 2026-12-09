//! The owner's Artifacts pages in the hub: the list with its drop zone (`/artifacts`), one
//! artifact (`/artifacts/{slug}`: preview, versions, files, comments, sharing), custom
//! domains (`/artifacts/domains`), the upload endpoints the page script uses, the
//! preview under `/a/…`, the Settings switch, and the nav item and Home tile. Every route
//! answers 404 while Artifacts is off; every change needs the owner's session and CSRF
//! token ([`Owner`]).

use std::sync::Arc;

use askama::Template;
use axum::Json;
use axum::Router;
use axum::body::Bytes;
use axum::extract::{DefaultBodyLimit, Form, Path, Query, State};
use axum::http::{HeaderMap, HeaderValue, StatusCode, Uri, header};
use axum::response::{Html, IntoResponse, Redirect, Response};
use axum::routing::{get, post, put};
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::wire::{NewComment, PublishFinish, PublishStart};
use mixtape_core::artifacts::{
    Artifact, BlobId, Domain, DomainName, DomainStatus, DomainTarget, Publisher, SiteRef, SiteSlug,
    Target, VersionNo, Visibility, limits,
};
use serde::{Deserialize, Serialize};

use super::gate::{self, FramesSelf, Surface};
use super::serve::{self, Site};
use super::{active, blocking, domains, now, settings, share};
use crate::change::{self, Actor, Owner, csrf_field};
use crate::compress::NoCompress;
use crate::edit::{day, when};
use crate::views::{NavItem, Page, Tile};
use crate::{AppError, AppState, icons};

/// A file's upload: its size limit and a little for the request around it.
const BLOB_BODY: usize = 26 << 20;
/// A `.zip` upload: a whole version's limit and a little more.
const ZIP_BODY: usize = 101 << 20;
/// Versions the Versions tab lists, newest first.
const VERSIONS_SHOWN: u32 = 50;

/// The Artifacts routes. All but the list off-state page and the Settings switch answer
/// 404 while Artifacts is off, before any extractor reads a body or a session.
pub(crate) fn routes(state: &AppState) -> Router<AppState> {
    Router::new()
        .route("/artifacts/domains", get(domains_page).post(domain_add))
        .route("/artifacts/domains/check", post(domain_check))
        .route("/artifacts/domains/attach", post(domain_attach))
        .route("/artifacts/domains/remove", post(domain_remove))
        .route("/artifacts/upload/start", post(upload_start))
        .route(
            "/artifacts/upload/blob/{sha}",
            put(upload_blob).layer(DefaultBodyLimit::max(BLOB_BODY)),
        )
        .route("/artifacts/upload/finish", post(upload_finish))
        .route(
            "/artifacts/upload/zip",
            post(upload_zip).layer(DefaultBodyLimit::max(ZIP_BODY)),
        )
        .route("/artifacts/{slug}", get(detail))
        .route("/artifacts/{slug}/promote", post(promote))
        .route("/artifacts/{slug}/visibility", post(visibility))
        .route("/artifacts/{slug}/shares", post(share_create))
        .route("/artifacts/{slug}/shares/{id}/revoke", post(share_revoke))
        .route("/artifacts/{slug}/comments", post(comment_add))
        .route(
            "/artifacts/{slug}/comments/{id}/resolve",
            post(comment_resolve),
        )
        .route("/artifacts/{slug}/delete", post(delete))
        .route("/artifacts/{slug}/restore", post(restore))
        .route("/artifacts/{slug}/export.zip", get(export))
        .route("/a/{site}", get(preview))
        .route("/a/{site}/", get(preview))
        .route("/a/{site}/{*path}", get(preview))
        .route_layer(axum::middleware::from_fn_with_state(state.clone(), only_on))
        .route("/artifacts", get(list))
        .route("/settings/artifacts", post(settings_save))
        .route("/settings/artifacts/public", post(public_settings_save))
}

pub(crate) async fn only_on(
    State(s): State<AppState>,
    req: axum::extract::Request,
    next: axum::middleware::Next,
) -> Response {
    if active(&s).is_none() {
        return AppError::NotFound.into_response();
    }
    next.run(req).await
}

// ---------------------------------------------------------------- shared bits

fn store(s: &AppState) -> Result<Arc<dyn ArtifactStore>, AppError> {
    active(s).ok_or(AppError::NotFound)
}

fn slug_of(raw: &str) -> Result<SiteSlug, AppError> {
    SiteSlug::new(raw).map_err(|_| AppError::NotFound)
}

/// "1.4 MB".
pub(crate) fn bytes(n: u64) -> String {
    const UNITS: [&str; 4] = ["KB", "MB", "GB", "TB"];
    if n < 1000 {
        return format!("{n} B");
    }
    #[allow(clippy::cast_precision_loss)] // a size in words
    let mut v = n as f64 / 1000.0;
    let mut unit = 0;
    while v >= 1000.0 && unit < UNITS.len() - 1 {
        v /= 1000.0;
        unit += 1;
    }
    if v < 10.0 {
        format!("{v:.1} {}", UNITS[unit])
    } else {
        format!("{v:.0} {}", UNITS[unit])
    }
}

fn vis_word(v: Visibility) -> &'static str {
    match v {
        Visibility::Private => "Private",
        Visibility::Public => "Public",
    }
}

fn see_other(to: &str) -> Response {
    Redirect::to(to).into_response()
}

/// A change's answer: JSON `{ok}` for the page script, or back to `next`.
fn done(headers: &HeaderMap, next: &str) -> Response {
    if crate::edit::wants_json(headers) {
        return Json(serde_json::json!({ "ok": true, "next": next })).into_response();
    }
    see_other(next)
}

#[derive(Serialize)]
struct ErrorJson {
    error: String,
}

/// A store refusal for the page script, with a status that says what kind.
#[allow(clippy::needless_pass_by_value)] // the refusal is spent here
pub(crate) fn json_error(e: StoreError) -> Response {
    let status = match &e {
        StoreError::NotFound => StatusCode::NOT_FOUND,
        StoreError::Refused(_) => StatusCode::FORBIDDEN,
        StoreError::Quota { .. } => StatusCode::PAYLOAD_TOO_LARGE,
        StoreError::Secret { .. } => StatusCode::UNPROCESSABLE_ENTITY,
        StoreError::Conflict(_) => StatusCode::CONFLICT,
        StoreError::Invalid(_) => StatusCode::BAD_REQUEST,
        StoreError::Io(m) => {
            tracing::error!("artifact store: {m}");
            return (
                StatusCode::INTERNAL_SERVER_ERROR,
                Json(ErrorJson {
                    error: "Something went wrong. Nothing was published.".into(),
                }),
            )
                .into_response();
        }
    };
    (
        status,
        Json(ErrorJson {
            error: e.to_string(),
        }),
    )
        .into_response()
}

fn form_error(headers: &HeaderMap, e: StoreError) -> Response {
    change::form_error(headers, AppError::from(e))
}

/// The page around an Artifacts view, with the nav item lit.
async fn frame(
    s: &AppState,
    headers: &HeaderMap,
    title: impl Into<String>,
) -> Result<Page, AppError> {
    let f = s.frame().await?;
    Ok(s.page_frame(headers, "/artifacts", title, &f))
}

/// Adds Artifacts to the nav, after Machines, while it is on. It wears no stripe: it
/// isn't one of the five things Mixtape carries to machines.
pub(crate) fn decorate_nav(page: &mut Page, s: &AppState, section: &str) {
    if !settings::enabled(s) {
        return;
    }
    page.nav.push(NavItem {
        stripe: "",
        icon: icons::section("Artifacts"),
        label: "Artifacts",
        href: "/artifacts".to_owned(),
        active: section == "/artifacts",
        sep: false,
    });
}

/// Home's Artifacts tile, unstriped, while Artifacts is on.
pub(crate) async fn home_tile(s: &AppState) -> Option<Tile> {
    let st = active(s)?;
    let all = blocking(move || st.list(false)).await.ok()?;
    let public = all
        .iter()
        .filter(|a| a.visibility == Visibility::Public)
        .count();
    let detail = if all.is_empty() {
        "None yet".to_owned()
    } else if public == 0 {
        "Private only".to_owned()
    } else if public == all.len() {
        "All public".to_owned()
    } else {
        format!("{public} public")
    };
    Some(Tile {
        stripe: "",
        label: "Artifacts",
        count: all.len(),
        detail,
        href: "/artifacts",
    })
}

/// The public URLs an artifact answers on, from the domains that serve it.
fn public_urls(a: &Artifact, all: &[Domain]) -> Vec<String> {
    if a.visibility != Visibility::Public {
        return Vec::new();
    }
    let mut out = Vec::new();
    for d in all.iter().filter(|d| d.status.serves()) {
        match (&d.name, &d.target) {
            (DomainName::Exact(n), DomainTarget::Artifact(s)) if *s == a.slug => {
                out.push(format!("https://{n}/"));
            }
            (DomainName::Exact(n), DomainTarget::AllPublic) => {
                out.push(format!("https://{n}/{}/", a.slug));
            }
            (DomainName::Wildcard(base), _) => out.push(format!("https://{}.{base}/", a.slug)),
            _ => {}
        }
    }
    out
}

// ---------------------------------------------------------------- the list

#[derive(Deserialize, Default)]
pub(crate) struct ListQuery {
    #[serde(default)]
    filter: String,
    #[serde(default)]
    flash: String,
}

struct Row {
    title: String,
    href: String,
    slug: String,
    vis: &'static str,
    shares: usize,
    live: String,
    updated: String,
}

struct DeletedRow {
    slug: String,
    title: String,
    deleted: String,
}

struct FilterLink {
    label: &'static str,
    href: &'static str,
    active: bool,
}

#[derive(Template)]
#[template(path = "artifacts_off.html")]
struct OffPage {
    page: Page,
}

#[derive(Template)]
#[template(path = "artifacts.html")]
struct ListPage {
    page: Page,
    rows: Vec<Row>,
    filters: Vec<FilterLink>,
    deleted: Vec<DeletedRow>,
    usage: String,
    quota: String,
    domains_count: usize,
    flash: &'static str,
    empty_line: &'static str,
}

fn list_flash(key: &str) -> &'static str {
    match key {
        "deleted" => "Moved to Recently deleted. Restore it within 30 days.",
        "restored" => "Restored.",
        _ => "",
    }
}

async fn list(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<ListQuery>,
) -> Result<Response, AppError> {
    let Some(st) = active(&s) else {
        let page = frame(&s, &headers, "Artifacts").await?;
        return Ok(Html(OffPage { page }.render()?).into_response());
    };
    let st2 = Arc::clone(&st);
    let (all, counts, domains_count) = blocking(move || {
        let all = st2.list(true)?;
        let t = now();
        let mut counts = Vec::with_capacity(all.len());
        for a in &all {
            let n = if a.deleted_at.is_some() {
                0
            } else {
                st2.shares(&a.slug)?.iter().filter(|l| l.live(t)).count()
            };
            counts.push(n);
        }
        let domains_count = st2.domains()?.len();
        Ok((all, counts, domains_count))
    })
    .await?;
    let filter = match q.filter.as_str() {
        "private" | "public" | "shared" => q.filter.as_str(),
        _ => "all",
    };
    let mut rows = Vec::new();
    let mut deleted = Vec::new();
    for (a, shares) in all.iter().zip(counts) {
        if let Some(at) = a.deleted_at {
            deleted.push(DeletedRow {
                slug: a.slug.to_string(),
                title: a.title.clone(),
                deleted: day(at),
            });
            continue;
        }
        let keep = match filter {
            "private" => a.visibility == Visibility::Private,
            "public" => a.visibility == Visibility::Public,
            "shared" => shares > 0,
            _ => true,
        };
        if !keep {
            continue;
        }
        let live = match (a.live, a.preview) {
            (Some(l), Some(p)) => format!("v{l} live · v{p} in preview"),
            (Some(l), None) => format!("v{l} live"),
            (None, Some(p)) => format!("v{p} in preview"),
            (None, None) => "no version yet".to_owned(),
        };
        rows.push(Row {
            title: a.title.clone(),
            href: format!("/artifacts/{}", a.slug),
            slug: a.slug.to_string(),
            vis: vis_word(a.visibility),
            shares,
            live,
            updated: day(a.updated_at),
        });
    }
    let filters = [
        ("All", "all", "/artifacts"),
        ("Private", "private", "/artifacts?filter=private"),
        ("Public", "public", "/artifacts?filter=public"),
        ("Shared", "shared", "/artifacts?filter=shared"),
    ]
    .into_iter()
    .map(|(label, key, href)| FilterLink {
        label,
        href,
        active: key == filter,
    })
    .collect();
    let mut page = frame(&s, &headers, "Artifacts").await?;
    let live_total = all.iter().filter(|a| a.deleted_at.is_none()).count();
    page.totals = format!("{live_total}");
    let empty_line = if live_total == 0 {
        "Nothing published yet. Use Upload HTML / files, Upload folder, or drop files above."
    } else {
        "None match this filter."
    };
    let html = ListPage {
        page,
        rows,
        filters,
        deleted,
        usage: bytes(st.usage_bytes()),
        quota: bytes(st.quota_bytes()),
        domains_count,
        flash: list_flash(&q.flash),
        empty_line,
    }
    .render()?;
    Ok(Html(html).into_response())
}

// ---------------------------------------------------------------- one artifact

#[derive(Deserialize, Default)]
pub(crate) struct DetailQuery {
    #[serde(default)]
    tab: String,
    #[serde(default)]
    v: Option<u32>,
    #[serde(default)]
    flash: String,
}

struct TabLink {
    label: &'static str,
    href: String,
    active: bool,
}

struct VersionRow {
    n: u32,
    message: String,
    by: String,
    at: String,
    size: String,
    files: usize,
    live: bool,
    preview: bool,
    selected: bool,
    href: String,
}

struct FileRow {
    path: String,
    size: String,
    mime: String,
    href: String,
}

struct CommentRow {
    id: String,
    version: u32,
    path: String,
    body: String,
    by: String,
    at: String,
    resolved: bool,
}

struct ShareRow {
    id: String,
    label: String,
    version: String,
    expires: String,
    password: bool,
    state: &'static str,
    live: bool,
}

struct AttachedDomain {
    name: String,
    status: String,
}

#[derive(Template)]
#[template(path = "artifact.html")]
#[allow(clippy::struct_excessive_bools)] // independent template display flags
struct DetailPage {
    page: Page,
    slug: String,
    title: String,
    description: String,
    vis: &'static str,
    public: bool,
    /// Public or has at least one live share link (new uploads default to Preview).
    seen_by_others: bool,
    tab: &'static str,
    tabs: Vec<TabLink>,
    /// The version the preview and the files show.
    shown: u32,
    frame_src: String,
    open_href: String,
    export_href: String,
    versions: Vec<VersionRow>,
    more_versions: u32,
    files: Vec<FileRow>,
    comments: Vec<CommentRow>,
    shares: Vec<ShareRow>,
    /// A share link just made: its URL, shown this once.
    new_link: Option<String>,
    attached: Vec<AttachedDomain>,
    /// Existing exact domains that can be pointed at this artifact.
    attachable_domains: Vec<String>,
    public_urls: Vec<String>,
    listener: bool,
    shares_ready: bool,
    flash: &'static str,
}

fn detail_flash(key: &str) -> &'static str {
    match key {
        "promoted" => "That version is live now.",
        "public" => "Public now, on the domains that serve it.",
        "private" => "Private now. Share links still work until you revoke them.",
        "revoked" => "Link revoked. It stopped working at once.",
        "comment" => "Comment added.",
        "resolved" => "Comment resolved.",
        "reopened" => "Comment reopened.",
        "published" => "Published.",
        "published_preview" => "Published to Preview. Review it below, then promote it when ready.",
        "attached" => "Domain attached.",
        _ => "",
    }
}

fn tab_of(raw: &str) -> &'static str {
    match raw {
        "versions" => "versions",
        "files" => "files",
        "comments" => "comments",
        "sharing" => "sharing",
        _ => "preview",
    }
}

async fn detail(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Query(q): Query<DetailQuery>,
) -> Result<Response, AppError> {
    let slug = slug_of(&raw)?;
    render_detail(
        &s,
        &headers,
        slug,
        tab_of(&q.tab),
        q.v,
        detail_flash(&q.flash),
        None,
    )
    .await
}

#[allow(clippy::too_many_lines)] // one page, tab by tab
async fn render_detail(
    s: &AppState,
    headers: &HeaderMap,
    slug: SiteSlug,
    tab: &'static str,
    asked: Option<u32>,
    flash: &'static str,
    new_link: Option<String>,
) -> Result<Response, AppError> {
    let st = store(s)?;
    let rt = Arc::clone(&s.artifact_rt);
    let st2 = Arc::clone(&st);
    let slug2 = slug.clone();
    let (a, manifests, comments, shares, all_domains) = blocking(move || {
        let Some(a) = st2.get(&slug2)? else {
            return Err(StoreError::NotFound);
        };
        let lowest = a.latest.saturating_sub(VERSIONS_SHOWN - 1).max(1);
        let mut manifests = Vec::new();
        for n in (lowest..=a.latest).rev() {
            if let Some(v) = VersionNo::new(n)
                && let Some(m) = rt.manifests.get(st2.as_ref(), &slug2, v)?
            {
                manifests.push(m);
            }
        }
        Ok((
            a,
            manifests,
            st2.comments(&slug2)?,
            st2.shares(&slug2)?,
            st2.domains()?,
        ))
    })
    .await?;
    let default_v = a.live.or(a.preview).map_or(a.latest, VersionNo::get);
    let shown = asked
        .filter(|n| manifests.iter().any(|m| m.version.get() == *n))
        .unwrap_or(default_v);
    let shown_ref = match (VersionNo::new(shown), asked) {
        (Some(v), Some(_)) => SiteRef::Version(slug.clone(), v).to_string(),
        _ => slug.to_string(),
    };
    let base = format!("/artifacts/{slug}");
    let tabs = [
        ("Preview", "preview"),
        ("Versions", "versions"),
        ("Files", "files"),
        ("Comments", "comments"),
        ("Sharing", "sharing"),
    ]
    .into_iter()
    .map(|(label, id)| TabLink {
        label,
        href: match asked {
            Some(v) => format!("{base}?tab={id}&v={v}"),
            None => format!("{base}?tab={id}"),
        },
        active: id == tab,
    })
    .collect();
    let versions: Vec<VersionRow> = manifests
        .iter()
        .map(|m| {
            let n = m.version.get();
            VersionRow {
                n,
                message: m.message.clone(),
                by: m.by.words(),
                at: when(m.at),
                size: bytes(m.total_bytes),
                files: m.files.len(),
                live: a.live == Some(m.version),
                preview: a.preview == Some(m.version),
                selected: n == shown,
                href: format!("{base}?tab=preview&v={n}"),
            }
        })
        .collect();
    let files = manifests
        .iter()
        .find(|m| m.version.get() == shown)
        .map_or_default(|m| {
            m.files
                .values()
                .map(|f| FileRow {
                    path: f.path.as_str().to_owned(),
                    size: bytes(f.size),
                    mime: f.mime.clone(),
                    href: format!(
                        "/a/{}--v{shown}/{}?raw",
                        slug,
                        f.path
                            .as_str()
                            .split('/')
                            .map(href_seg)
                            .collect::<Vec<_>>()
                            .join("/")
                    ),
                })
                .collect()
        });
    let mut comments: Vec<CommentRow> = comments
        .into_iter()
        .map(|c| CommentRow {
            id: c.id,
            version: c.version.get(),
            path: c.path.map_or_default(|p| p.as_str().to_owned()),
            body: c.body,
            by: c.by.words(),
            at: when(c.at),
            resolved: c.resolved,
        })
        .collect();
    comments.sort_by(|a, b| a.resolved.cmp(&b.resolved).then(b.at.cmp(&a.at)));
    let t = now();
    let shares: Vec<ShareRow> = shares
        .into_iter()
        .rev()
        .map(|l| ShareRow {
            live: l.live(t),
            state: if l.revoked {
                "Revoked"
            } else if l.live(t) {
                "Working"
            } else {
                "Expired"
            },
            id: l.id,
            label: if l.label.is_empty() {
                "Untitled link".to_owned()
            } else {
                l.label
            },
            version: l
                .version
                .map_or_else(|| "live version".to_owned(), |v| format!("v{v}")),
            expires: l.expires_at.map_or_else(
                || "never expires".to_owned(),
                |e| format!("until {}", when(e)),
            ),
            password: l.password.is_some(),
        })
        .collect();
    let attached = all_domains
        .iter()
        .filter(|d| match &d.target {
            DomainTarget::Artifact(x) => *x == slug,
            DomainTarget::AllPublic => true,
        })
        .map(|d| AttachedDomain {
            name: d.name.display(),
            status: status_word(&d.status).to_owned(),
        })
        .collect();
    let attachable_domains: Vec<String> = all_domains
        .iter()
        .filter(|d| {
            matches!(d.name, DomainName::Exact(_))
                && !matches!(&d.target, DomainTarget::Artifact(x) if *x == slug)
        })
        .map(|d| d.name.display())
        .collect();
    let cfg = s.artifact_rt.config();
    let listener = cfg.listener();
    let mut page = frame(s, headers, a.title.clone()).await?;
    page.is_detail = true;
    page.back_href = Some("/artifacts".to_owned());
    page.totals = slug.to_string();
    let public_urls = public_urls(&a, &all_domains);
    let more_versions = a.latest.saturating_sub(VERSIONS_SHOWN);
    let secret_shown = new_link.is_some();
    // The frame and Open go straight to the granted address, so the sandbox's own files
    // load (see `gate`).
    let grant = share::make_preview_grant(&st.grant_key(), &shown_ref, now());
    let has_live_shares = shares.iter().any(|l| l.live);
    let seen_by_others = a.visibility == Visibility::Public || has_live_shares;
    let html = DetailPage {
        page,
        slug: slug.to_string(),
        title: a.title.clone(),
        description: a.description.clone(),
        vis: vis_word(a.visibility),
        public: a.visibility == Visibility::Public,
        seen_by_others,
        tab,
        tabs,
        shown,
        frame_src: format!("/a/~{grant}/{shown_ref}/"),
        open_href: format!("/a/~{grant}/{shown_ref}/"),
        export_href: format!("{base}/export.zip?v={shown}"),
        versions,
        more_versions,
        files,
        comments,
        shares,
        new_link,
        attached,
        attachable_domains,
        public_urls,
        listener,
        shares_ready: listener && cfg.public_origin().is_some(),
        flash,
    }
    .render()?;
    let mut res = Html(html).into_response();
    // Only this page may frame the preview (`frame-src 'self'`).
    res.extensions_mut().insert(FramesSelf);
    if secret_shown {
        res.extensions_mut().insert(NoCompress);
    }
    Ok(res)
}

/// A path segment written into a link.
fn href_seg(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

// ---------------------------------------------------------------- changes to one artifact

#[derive(Deserialize)]
pub(crate) struct CsrfOnly {
    #[serde(default)]
    csrf: String,
}

#[derive(Deserialize)]
pub(crate) struct PromoteForm {
    #[serde(default)]
    csrf: String,
    version: u32,
}

#[derive(Deserialize)]
pub(crate) struct VisibilityForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    visibility: String,
}

#[derive(Deserialize)]
pub(crate) struct ShareForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    label: String,
    #[serde(default)]
    version: String,
    #[serde(default)]
    expires: String,
    #[serde(default)]
    password: String,
}

#[derive(Deserialize)]
pub(crate) struct CommentForm {
    #[serde(default)]
    csrf: String,
    version: u32,
    #[serde(default)]
    path: String,
    #[serde(default)]
    body: String,
}

#[derive(Deserialize)]
pub(crate) struct ResolveForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    resolved: String,
}

csrf_field!(
    CsrfOnly,
    PromoteForm,
    VisibilityForm,
    ShareForm,
    CommentForm,
    ResolveForm
);

async fn promote(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<PromoteForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let Some(v) = VersionNo::new(f.version) else {
        return Err(AppError::Bad("Pick a version.".into()));
    };
    let s2 = slug.clone();
    match blocking(move || st.promote(&Publisher::Owner, &s2, v)).await {
        Ok(_) => Ok(done(
            &headers,
            &format!("/artifacts/{slug}?tab=versions&flash=promoted"),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn visibility(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<VisibilityForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let vis = match f.visibility.as_str() {
        "public" => {
            if !s.artifact_rt.listener() {
                return Ok(change::form_error(
                    &headers,
                    AppError::Bad(
                        "Public artifacts need the public listener. Turn it on in Settings → Artifacts or on the Custom domains page.".into(),
                    ),
                ));
            }
            Visibility::Public
        }
        "private" => Visibility::Private,
        _ => return Err(AppError::Bad("Pick Private or Public.".into())),
    };
    let s2 = slug.clone();
    match blocking(move || st.set_visibility(&Publisher::Owner, &s2, vis)).await {
        Ok(_) => Ok(done(
            &headers,
            &format!(
                "/artifacts/{slug}?tab=sharing&flash={}",
                if vis == Visibility::Public {
                    "public"
                } else {
                    "private"
                }
            ),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn share_create(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<ShareForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let version = match f.version.as_str() {
        "" | "live" => None,
        n => Some(
            n.trim_start_matches('v')
                .parse::<u32>()
                .ok()
                .and_then(VersionNo::new)
                .ok_or_else(|| AppError::Bad("Pick a version.".into()))?,
        ),
    };
    let days = match f.expires.as_str() {
        "" | "never" => None,
        d => Some(
            d.parse::<u64>()
                .map_err(|_| AppError::Bad("Pick when the link expires.".into()))?,
        ),
    };
    let want = share::NewLink {
        label: f.label,
        version,
        days,
        password: Some(f.password),
    };
    match share::create(&s, st, Publisher::Owner, slug.clone(), want).await {
        // The token is shown on this answer only: the store keeps its hash.
        Ok(Ok((_, url))) => render_detail(&s, &headers, slug, "sharing", None, "", Some(url)).await,
        Ok(Err(e)) => Ok(form_error(&headers, e)),
        Err(e) => Ok(change::form_error(&headers, e)),
    }
}

async fn share_revoke(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((raw, id)): Path<(String, String)>,
    Owner { .. }: Owner<Form<CsrfOnly>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let s2 = slug.clone();
    match blocking(move || st.revoke_share(&Publisher::Owner, &s2, &id)).await {
        Ok(()) => Ok(done(
            &headers,
            &format!("/artifacts/{slug}?tab=sharing&flash=revoked"),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn comment_add(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { body: Form(f), .. }: Owner<Form<CommentForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let Some(version) = VersionNo::new(f.version) else {
        return Err(AppError::Bad("Pick a version.".into()));
    };
    let path = f.path.trim().trim_start_matches('/');
    let c = NewComment {
        version,
        path: (!path.is_empty()).then(|| path.to_owned()),
        body: f.body,
        reply_to: None,
    };
    let s2 = slug.clone();
    match blocking(move || st.add_comment(&Publisher::Owner, &s2, c)).await {
        Ok(_) => Ok(done(
            &headers,
            &format!("/artifacts/{slug}?tab=comments&flash=comment"),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn comment_resolve(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path((raw, id)): Path<(String, String)>,
    Owner { body: Form(f), .. }: Owner<Form<ResolveForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    let resolved = f.resolved != "0";
    let s2 = slug.clone();
    match blocking(move || st.resolve_comment(&Publisher::Owner, &s2, &id, resolved)).await {
        Ok(()) => Ok(done(
            &headers,
            &format!(
                "/artifacts/{slug}?tab=comments&flash={}",
                if resolved { "resolved" } else { "reopened" }
            ),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn delete(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { .. }: Owner<Form<CsrfOnly>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    match blocking(move || st.delete(&Publisher::Owner, &slug)).await {
        Ok(()) => Ok(done(&headers, "/artifacts?flash=deleted")),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn restore(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(raw): Path<String>,
    Owner { .. }: Owner<Form<CsrfOnly>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    match blocking(move || st.restore(&Publisher::Owner, &slug)).await {
        Ok(()) => Ok(done(&headers, "/artifacts?flash=restored")),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

#[derive(Deserialize, Default)]
pub(crate) struct ExportQuery {
    #[serde(default)]
    v: Option<u32>,
}

async fn export(
    State(s): State<AppState>,
    Path(raw): Path<String>,
    Query(q): Query<ExportQuery>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let slug = slug_of(&raw)?;
    super::export_zip(Arc::clone(&s.artifact_rt), st, slug, q.v).await
}

// ---------------------------------------------------------------- uploads

/// The owner's session and CSRF header, checked from the headers alone, so a request
/// without them is refused before an upload's body (up to 101 MiB) is read. [`Owner`]
/// checks again once it has the body.
struct SignedIn;

impl axum::extract::FromRequestParts<AppState> for SignedIn {
    type Rejection = Response;

    fn from_request_parts(
        parts: &mut axum::http::request::Parts,
        s: &AppState,
    ) -> impl std::future::Future<Output = Result<Self, Response>> + Send {
        let checked = match s.writer.as_ref() {
            None => Err(change::ChangeError::ReadOnly.into_response(&parts.headers)),
            Some(w) if w.authorised(&parts.headers, crate::edit::csrf_header(&parts.headers)) => {
                Ok(Self)
            }
            Some(_) => Err(change::ChangeError::Forbidden.into_response(&parts.headers)),
        };
        std::future::ready(checked)
    }
}

async fn upload_start(
    State(s): State<AppState>,
    Owner {
        body: Json(req), ..
    }: Owner<Json<PublishStart>>,
) -> Response {
    let Some(st) = active(&s) else {
        return AppError::NotFound.into_response();
    };
    match blocking(move || st.start(&Publisher::Owner, req)).await {
        Ok(started) => Json(started).into_response(),
        Err(e) => json_error(e),
    }
}

async fn upload_blob(
    State(s): State<AppState>,
    Path(sha): Path<String>,
    _: SignedIn,
    Owner { body, .. }: Owner<Bytes>,
) -> Response {
    let Some(st) = active(&s) else {
        return AppError::NotFound.into_response();
    };
    let Ok(expected) = BlobId::parse(&sha) else {
        return json_error(StoreError::Invalid("That isn't a SHA-256.".into()));
    };
    match blocking(move || {
        st.put_blob(
            &Publisher::Owner,
            Some(&expected),
            limits::MAX_FILE_BYTES,
            &mut &body[..],
        )
    })
    .await
    {
        Ok(id) => Json(serde_json::json!({ "sha256": id.hex() })).into_response(),
        Err(e) => json_error(e),
    }
}

async fn upload_finish(
    State(s): State<AppState>,
    Owner {
        body: Json(req), ..
    }: Owner<Json<PublishFinish>>,
) -> Response {
    let Some(st) = active(&s) else {
        return AppError::NotFound.into_response();
    };
    match blocking(move || st.finish(&Publisher::Owner, req)).await {
        Ok(p) => Json(p).into_response(),
        Err(e) => json_error(e),
    }
}

#[derive(Deserialize, Default)]
pub(crate) struct ZipQuery {
    #[serde(default)]
    slug: String,
    #[serde(default)]
    title: String,
    #[serde(default)]
    message: String,
    #[serde(default)]
    preview: Option<String>,
}

async fn upload_zip(
    State(s): State<AppState>,
    Query(q): Query<ZipQuery>,
    _: SignedIn,
    Owner { body, .. }: Owner<Bytes>,
) -> Response {
    let Some(st) = active(&s) else {
        return AppError::NotFound.into_response();
    };
    let slug = if q.slug.is_empty() {
        SiteSlug::suggest(&q.title).map(|s| s.to_string())
    } else {
        Some(q.slug.clone())
    };
    let Some(slug) = slug else {
        return json_error(StoreError::Invalid("Name the artifact first.".into()));
    };
    let title = (!q.title.trim().is_empty()).then(|| q.title.trim().to_owned());
    let message = if q.message.trim().is_empty() {
        "Uploaded a .zip".to_owned()
    } else {
        q.message.trim().to_owned()
    };
    let target = if q
        .preview
        .as_deref()
        .is_some_and(|v| !matches!(v, "0" | "false"))
    {
        Target::Preview
    } else {
        Target::Live
    };
    let done = blocking(move || {
        super::publish_zip(
            st.as_ref(),
            &Publisher::Owner,
            (slug, title, message),
            target,
            &body,
        )
    })
    .await;
    match done {
        Ok(p) => Json(p).into_response(),
        Err(e) => json_error(e),
    }
}

// ---------------------------------------------------------------- the preview under /a/

/// `/a/[~<grant>/]<slug>[--v<n>]/…`: the owner's preview, sandboxed in its own opaque
/// origin by the headers [`gate`] sets; never anything the hub's own pages could be
/// confused with. A navigation from the hub is sent on to the address with a grant for the
/// site, under which the sandbox's own files load ([`gate::hub_request`]).
async fn preview(State(s): State<AppState>, uri: Uri, headers: HeaderMap) -> Response {
    let Some(st) = active(&s) else {
        return AppError::NotFound.into_response();
    };
    let rest = uri.path().strip_prefix("/a/").unwrap_or_default();
    let (grant, rest) = match rest.strip_prefix('~') {
        Some(g) => {
            let (g, r) = g.split_once('/').unwrap_or((g, ""));
            (Some(g), r)
        }
        None => (None, rest),
    };
    let (seg, tail) = rest
        .split_once('/')
        .map_or((rest, None), |(a, b)| (a, Some(b)));
    let key = st.grant_key();
    let at = now();
    let granted = grant.is_some_and(|g| share::check_preview_grant(&key, seg, g, at));
    if s.passkey_only {
        let signed_in = s
            .writer
            .as_ref()
            .is_some_and(|w| w.auth.session(&headers).is_some());
        // Fail closed in passkey-only mode: unauthenticated requests to `/a/~*` MUST hold
        // a valid HMAC preview grant for `seg` and must never fall through to `hub_request`
        // (which would otherwise serve without fetch metadata or mint a new grant redirect).
        if !signed_in && !granted {
            return serve::plain(
                Surface::Hub,
                StatusCode::FORBIDDEN,
                "Sign in with a passkey to preview artifacts.\n",
            );
        }
    }
    let host = headers
        .get(header::HOST)
        .and_then(|v| v.to_str().ok())
        .unwrap_or_default();
    let admit = gate::hub_request(&headers, granted, host);
    if admit == gate::HubAdmit::Refuse {
        return serve::plain(
            Surface::Hub,
            StatusCode::FORBIDDEN,
            "Open this from the hub's own pages.\n",
        );
    }
    let Ok(site_ref) = SiteRef::parse(seg) else {
        return serve::plain(Surface::Hub, StatusCode::NOT_FOUND, "Not found.\n");
    };
    let prefix = match grant {
        Some(g) => format!("/a/~{g}/{seg}"),
        None => format!("/a/{seg}"),
    };
    let query = uri.query().map_or_else(String::new, |q| format!("?{q}"));
    if admit == gate::HubAdmit::Grant {
        let fresh = share::make_preview_grant(&key, seg, at);
        let to = format!("/a/~{fresh}/{seg}/{}{query}", tail.unwrap_or_default());
        let mut res = serve::plain(Surface::Hub, StatusCode::FOUND, "");
        if let Ok(v) = HeaderValue::from_str(&to) {
            res.headers_mut().insert(header::LOCATION, v);
        }
        return res;
    }
    let Some(tail) = tail else {
        let mut res = serve::plain(Surface::Hub, StatusCode::PERMANENT_REDIRECT, "");
        if let Ok(v) = HeaderValue::from_str(&format!("{prefix}/{query}")) {
            res.headers_mut().insert(header::LOCATION, v);
        }
        return res;
    };
    let rt = Arc::clone(&s.artifact_rt);
    let st2 = Arc::clone(&st);
    let r2 = site_ref.clone();
    let found = blocking(move || {
        let Some(a) = st2.get(r2.slug())? else {
            return Ok(None);
        };
        let v = match r2.version() {
            Some(v) if v.get() <= a.latest => v,
            Some(_) => return Ok(None),
            None => match a.live.or(a.preview).or_else(|| VersionNo::new(a.latest)) {
                Some(v) => v,
                None => return Ok(None),
            },
        };
        rt.manifests.get(st2.as_ref(), r2.slug(), v)
    })
    .await;
    let Ok(Some(manifest)) = found else {
        return serve::plain(Surface::Hub, StatusCode::NOT_FOUND, "Not found.\n");
    };
    let site = Site {
        manifest,
        prefix,
        surface: Surface::Hub,
        immutable: site_ref.version().is_some(),
    };
    let mut res = serve::respond(st, site, &format!("/{tail}"), uri.query(), &headers).await;
    if admit == gate::HubAdmit::ServeToSandbox {
        gate::open_to_sandbox(&headers, res.headers_mut());
    }
    res
}

// ---------------------------------------------------------------- domains

#[allow(clippy::struct_excessive_bools)] // independent template display flags
struct DomainView {
    name: String,
    status: &'static str,
    ok: bool,
    verified_pending_proxy: bool,
    problem: String,
    checked: String,
    target: String,
    target_value: String,
    wildcard: bool,
    records: Vec<(&'static str, String, String)>,
    snippets: Vec<domains::Snippet>,
    open: bool,
    /// What the name's address records say now (only for the domain just checked).
    points: Vec<String>,
}

struct TargetChoice {
    value: String,
    label: String,
}

#[derive(Template)]
#[template(path = "artifacts_domains.html")]
#[allow(clippy::struct_excessive_bools)] // independent template toggle flags
struct DomainsPage {
    page: Page,
    listener: bool,
    bind: String,
    bind_input: String,
    bind_from_file: bool,
    share_url: String,
    public_url_from_file: bool,
    selected_target: String,
    listener_next: String,
    rows: Vec<DomainView>,
    targets: Vec<TargetChoice>,
    flash: String,
}

fn status_word(st: &DomainStatus) -> &'static str {
    match st {
        DomainStatus::PendingDns => "Waiting for DNS",
        DomainStatus::Verified => "Verified, not reaching this hub yet",
        DomainStatus::Active => "Live",
        DomainStatus::Failing(_) => "Check failed",
    }
}

#[derive(Deserialize, Default)]
pub(crate) struct DomainsQuery {
    #[serde(default)]
    d: String,
    #[serde(default)]
    target: String,
    #[serde(default)]
    flash: String,
}

fn domains_flash(flash: &str, name: &str, all: &[Domain]) -> String {
    match flash {
        "added" => "Added. Add the DNS records below, then check.".to_owned(),
        "removed" => "Domain removed.".to_owned(),
        "attached" => "Saved.".to_owned(),
        "listener_on" => "Public listener enabled. Add a custom domain below.".to_owned(),
        "listener_saved" => "Public listener settings saved.".to_owned(),
        "listener_off" => "Public listener turned off.".to_owned(),
        "checked" => format!(
            "Checked: {}.",
            all.iter()
                .find(|d| d.name.display() == name)
                .map_or("done", |d| status_word(&d.status))
        ),
        _ => String::new(),
    }
}

async fn domains_page(
    State(s): State<AppState>,
    headers: HeaderMap,
    Query(q): Query<DomainsQuery>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let (all, arts) = blocking(move || Ok((st.domains()?, st.list(false)?))).await?;
    let live = s.artifact_rt.live_config();
    let bind = live.config.bind.clone().unwrap_or_default();
    let bind_input = if bind.is_empty() {
        super::DEFAULT_PUBLIC_BIND.to_owned()
    } else {
        bind.clone()
    };
    let share_url = live.config.public_origin().unwrap_or_default();
    // Only the domain just checked is looked up: each lookup may wait seconds.
    let points = match all.iter().find(|d| d.name.display() == q.d) {
        Some(d) => domains::addresses(live.config.dns_resolver, &d.name).await,
        None => Vec::new(),
    };
    let rows = all
        .iter()
        .map(|d| {
            let name = d.name.display();
            DomainView {
                status: status_word(&d.status),
                ok: matches!(d.status, DomainStatus::Active),
                verified_pending_proxy: matches!(d.status, DomainStatus::Verified),
                problem: match &d.status {
                    DomainStatus::Failing(m) => m.clone(),
                    _ => String::new(),
                },
                checked: d.checked_at.map_or_default(when),
                target: match &d.target {
                    DomainTarget::AllPublic => "Every public artifact".to_owned(),
                    DomainTarget::Artifact(a) => a.to_string(),
                },
                target_value: match &d.target {
                    DomainTarget::AllPublic => "all".to_owned(),
                    DomainTarget::Artifact(a) => a.to_string(),
                },
                wildcard: matches!(d.name, DomainName::Wildcard(_)),
                records: domains::records(d),
                snippets: domains::snippets(&d.name, &bind_input),
                points: if q.d == name {
                    points.clone()
                } else {
                    Vec::new()
                },
                open: q.d == name || !d.status.serves(),
                name,
            }
        })
        .collect();
    let mut targets = vec![TargetChoice {
        value: "all".into(),
        label: "Every public artifact".into(),
    }];
    targets.extend(arts.iter().map(|a| TargetChoice {
        value: a.slug.to_string(),
        label: format!("{} ({})", a.title, a.slug),
    }));
    let selected_target = if !q.target.is_empty() && targets.iter().any(|t| t.value == q.target) {
        q.target.clone()
    } else {
        "all".to_owned()
    };
    let listener_next = if selected_target == "all" {
        "/artifacts/domains".to_owned()
    } else {
        format!("/artifacts/domains?target={}", href_seg(&selected_target))
    };
    let mut page = frame(&s, &headers, "Domains").await?;
    page.back_href = Some("/artifacts".to_owned());
    let flash = domains_flash(q.flash.as_str(), &q.d, &all);
    Ok(Html(
        DomainsPage {
            page,
            listener: live.config.listener(),
            bind,
            bind_input,
            bind_from_file: live.bind_from_file,
            share_url,
            public_url_from_file: live.public_url_from_file,
            selected_target,
            listener_next,
            rows,
            targets,
            flash,
        }
        .render()?,
    )
    .into_response())
}

#[derive(Deserialize)]
pub(crate) struct DomainForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    name: String,
    #[serde(default)]
    target: String,
    #[serde(default)]
    next: String,
}

csrf_field!(DomainForm);

fn target_of(raw: &str) -> Result<DomainTarget, AppError> {
    domains::target_of(raw).map_err(AppError::Bad)
}

fn needs_listener(s: &AppState, headers: &HeaderMap) -> Option<Response> {
    (!s.artifact_rt.listener()).then(|| {
        change::form_error(
            headers,
            AppError::Bad(
                "Domains need the public listener. Turn it on in Settings → Artifacts or on the Custom domains page.".into(),
            ),
        )
    })
}

async fn domain_add(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    if let Some(r) = needs_listener(&s, &headers) {
        return Ok(r);
    }
    let own = domains::own_hosts(&s);
    match domains::add(st, Publisher::Owner, (&f.name, &f.target), &own).await {
        Ok(Ok(d)) => Ok(done(
            &headers,
            &format!("/artifacts/domains?d={}&flash=added", d.name.display()),
        )),
        Ok(Err(e)) => Ok(form_error(&headers, e)),
        Err(e) => Ok(change::form_error(&headers, e)),
    }
}

async fn domain_check(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    if let Some(r) = needs_listener(&s, &headers) {
        return Ok(r);
    }
    let name = f.name.trim().to_owned();
    match domains::recheck(s.artifact_rt.dns_resolver(), st, Publisher::Owner, &name).await? {
        Ok(_) => Ok(done(
            &headers,
            &format!("/artifacts/domains?d={name}&flash=checked"),
        )),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn domain_attach(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    if let Some(r) = needs_listener(&s, &headers) {
        return Ok(r);
    }
    let target = target_of(&f.target)?;
    let name = f.name.trim().to_owned();
    let n2 = name.clone();
    let next = if f.next.trim().is_empty() {
        format!("/artifacts/domains?d={name}&flash=attached")
    } else {
        crate::auth::safe_next(&f.next)
    };
    match blocking(move || st.attach_domain(&Publisher::Owner, &n2, target)).await {
        Ok(()) => Ok(done(&headers, &next)),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

async fn domain_remove(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<DomainForm>>,
) -> Result<Response, AppError> {
    let st = store(&s)?;
    let name = f.name.trim().to_owned();
    match blocking(move || st.remove_domain(&Publisher::Owner, &name)).await {
        Ok(()) => Ok(done(&headers, "/artifacts/domains?flash=removed")),
        Err(e) => Ok(form_error(&headers, e)),
    }
}

// ---------------------------------------------------------------- Settings

/// Settings' Artifacts section, on a hub with a store.
#[allow(clippy::struct_excessive_bools)] // independent settings state flags
pub(crate) struct SettingsView {
    pub enabled: bool,
    pub listener: bool,
    pub bind: String,
    pub bind_input: String,
    pub bind_from_file: bool,
    pub share_url: String,
    pub public_url_from_file: bool,
    pub domains_active: usize,
    pub domains_total: usize,
    pub usage: String,
    pub quota: String,
    pub percent: u64,
}

pub(crate) async fn settings_view(s: &AppState) -> Option<SettingsView> {
    let st = s.artifacts.clone()?;
    let live = s.artifact_rt.live_config();
    let c = &live.config;
    let (used, quota) = (st.usage_bytes(), st.quota_bytes());
    let domains = blocking(move || st.domains()).await.unwrap_or_default();
    let domains_total = domains.len();
    let domains_active = domains
        .iter()
        .filter(|d| matches!(d.status, DomainStatus::Active))
        .count();
    let bind = c.bind.clone().unwrap_or_default();
    let bind_input = if bind.is_empty() {
        super::DEFAULT_PUBLIC_BIND.to_owned()
    } else {
        bind.clone()
    };
    Some(SettingsView {
        enabled: settings::enabled(s),
        listener: c.listener(),
        bind,
        bind_input,
        bind_from_file: live.bind_from_file,
        share_url: c.public_origin().unwrap_or_default(),
        public_url_from_file: live.public_url_from_file,
        domains_active,
        domains_total,
        usage: bytes(used),
        quota: bytes(quota),
        percent: (used.saturating_mul(100))
            .checked_div(quota)
            .unwrap_or(0)
            .min(100),
    })
}

#[derive(Deserialize)]
pub(crate) struct SwitchForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    mode: String,
}

#[derive(Deserialize)]
pub(crate) struct PublicSettingsForm {
    #[serde(default)]
    csrf: String,
    #[serde(default)]
    action: String,
    #[serde(default)]
    bind: String,
    #[serde(default)]
    public_url: String,
    #[serde(default)]
    next: String,
}

csrf_field!(SwitchForm, PublicSettingsForm);

fn append_flash(base: &str, flash: &str) -> String {
    let (path, frag) = match base.split_once('#') {
        Some((p, f)) => (p, format!("#{f}")),
        None => (base, String::new()),
    };
    if path.contains("?flash=") || path.contains("&flash=") {
        return format!("{path}{frag}");
    }
    let sep = if path.contains('?') { '&' } else { '?' };
    format!("{path}{sep}flash={flash}{frag}")
}

async fn public_settings_save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<PublicSettingsForm>>,
) -> Result<Response, AppError> {
    if s.artifacts.is_none() {
        return Err(AppError::NotFound);
    }
    let action = match f.action.trim() {
        "disable" | "off" => settings::PublicAction::Disable,
        "" | "enable" | "save" => settings::PublicAction::EnableOrSave {
            bind: f.bind,
            public_url: f.public_url,
        },
        _ => {
            return Ok(change::form_error(
                &headers,
                AppError::Bad("Unknown public listener action.".into()),
            ));
        }
    };
    match settings::apply_public_settings(&s, action).await {
        Ok(kind) => {
            let base = if f.next.trim().is_empty() {
                "/settings#artifacts".to_owned()
            } else {
                crate::auth::safe_next(&f.next)
            };
            let next = if base.starts_with("/artifacts/domains") {
                let flash = match kind {
                    settings::PublicUpdateKind::Enabled => "listener_on",
                    settings::PublicUpdateKind::Saved => "listener_saved",
                    settings::PublicUpdateKind::Disabled => "listener_off",
                };
                append_flash(&base, flash)
            } else {
                append_flash(&base, "saved")
            };
            Ok(done(&headers, &next))
        }
        Err(msg) => Ok(change::form_error(&headers, AppError::Bad(msg))),
    }
}

async fn settings_save(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner { body: Form(f), .. }: Owner<Form<SwitchForm>>,
) -> Result<Response, AppError> {
    if s.artifacts.is_none() {
        return Err(AppError::NotFound);
    }
    let on = match f.mode.as_str() {
        "on" | "true" | "1" => true,
        "off" | "false" | "0" => false,
        _ => {
            return Ok(change::form_error(
                &headers,
                AppError::Bad("Artifacts must be on or off.".into()),
            ));
        }
    };
    let res = settings::set_enabled(
        &s,
        Actor::Owner {
            headers: &headers,
            csrf: &f.csrf,
        },
        on,
    )
    .await;
    Ok(match res {
        Ok(outcome) => change::respond(&s, &headers, &outcome, "/settings#artifacts").await,
        Err(e) => e.into_response(&headers),
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sizes_read_as_words() {
        assert_eq!(bytes(12), "12 B");
        assert_eq!(bytes(1_400), "1.4 KB");
        assert_eq!(bytes(25_000_000), "25 MB");
        assert_eq!(bytes(5_000_000_000), "5.0 GB");
    }
}
