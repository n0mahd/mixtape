//! The artifacts API for `mixtaped artifacts` and paired machines (decision 0111): bearer
//! routes that speak [`mixtape_core::artifacts::wire`] as JSON.
//!
//! Who calls decides what they may do ([`Caller`]):
//! - the owner's CLI token is [`Publisher::Cli`], with the owner's powers;
//! - a paired machine's client token is [`Publisher::Agent`]: it may publish, promote a
//!   private artifact nobody else sees, read manifests and files, and read and answer
//!   comments, and an agent's publish to anything others see lands in preview
//!   ([`mixtape_core::artifacts::policy::may`], which the store applies to every call).
//!
//! `/api/admin/artifacts/*` (visibility, share links, domains, delete and restore) takes the
//! CLI token only ([`OwnerCli`]): a machine's token is refused there before the body is
//! read. While Artifacts is off every route answers 404, except the switch itself
//! (`POST /api/admin/settings/artifacts`).

use std::future::Future;
use std::sync::Arc;

use axum::body::Bytes;
use axum::extract::{DefaultBodyLimit, FromRequestParts, Path, Query, State};
use axum::http::request::Parts;
use axum::http::{HeaderMap, HeaderValue, StatusCode, header};
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post, put};
use axum::{Json, Router};
use mixtape_core::artifacts::policy::{self, Action};
use mixtape_core::artifacts::port::{ArtifactStore, StoreError};
use mixtape_core::artifacts::wire::{
    ArtifactIndex, ArtifactSummary, NewComment, Promote, PublishFinish, PublishStart,
};
use mixtape_core::artifacts::{
    ARTIFACTS_FILE, BlobId, Domain, Publisher, ShareLink, SiteSlug, Target, VersionNo, Visibility,
    limits,
};
use serde::{Deserialize, Serialize};
use serde_json::json;

use crate::AppState;
use crate::admin_api::{self, Cli};
use crate::artifacts::pages::{json_error, only_on};
use crate::artifacts::{self, active, blocking, domains, now, serve, settings, share};
use crate::change::Actor;
use crate::compress::NoCompress;

/// A file's upload: its size limit and a little for the request around it.
const BLOB_BODY: usize = 26 << 20;
/// A `.zip` upload: a whole version's limit and a little more.
const ZIP_BODY: usize = 101 << 20;
/// Versions `GET /api/artifacts/{slug}` lists, newest first.
const VERSIONS_LISTED: u32 = 200;

pub(crate) fn routes(state: &AppState) -> Router<AppState> {
    Router::new()
        .route("/api/artifacts/index", get(index))
        .route("/api/artifacts/blob/{sha}", get(blob))
        .route("/api/artifacts/{slug}", get(show))
        .route("/api/artifacts/{slug}/v/{n}", get(manifest))
        .route("/api/artifacts/{slug}/publish/start", post(start))
        .route(
            "/api/artifacts/{slug}/draft/{id}/blob/{sha}",
            put(put_blob).layer(DefaultBodyLimit::max(BLOB_BODY)),
        )
        .route("/api/artifacts/{slug}/draft/{id}/finish", post(finish))
        .route(
            "/api/artifacts/{slug}/zip",
            post(zip).layer(DefaultBodyLimit::max(ZIP_BODY)),
        )
        .route("/api/artifacts/{slug}/promote", post(promote))
        .route(
            "/api/artifacts/{slug}/comments",
            get(comments).post(comment),
        )
        .route("/api/artifacts/{slug}/export.zip", get(export))
        .route(
            "/api/admin/artifacts/domains",
            get(domains_list).post(domain_add),
        )
        .route("/api/admin/artifacts/domains/check", post(domain_check))
        .route("/api/admin/artifacts/domains/attach", post(domain_attach))
        .route("/api/admin/artifacts/domains/remove", post(domain_remove))
        .route("/api/admin/artifacts/{slug}/visibility", post(visibility))
        .route(
            "/api/admin/artifacts/{slug}/shares",
            get(shares).post(share_create),
        )
        .route(
            "/api/admin/artifacts/{slug}/shares/{id}/revoke",
            post(share_revoke),
        )
        .route("/api/admin/artifacts/{slug}/delete", post(delete))
        .route("/api/admin/artifacts/{slug}/restore", post(restore))
        .route_layer(axum::middleware::from_fn_with_state(state.clone(), only_on))
        .route("/api/admin/settings/artifacts", post(switch))
}

// ---------------------------------------------------------------- who calls

/// Marks an answer whose `Cache-Control` the hub's security headers keep: a blob, named by
/// its own hash, never changes.
#[derive(Clone, Copy)]
pub(crate) struct Immutable;

fn error(status: StatusCode, message: &str) -> Response {
    (status, Json(json!({ "error": message }))).into_response()
}

/// Who a request is from: the owner's CLI token, or a paired machine's client token.
pub(crate) struct Caller(pub Publisher);

/// A refusal on its way out (boxed: a `Response` is large next to what succeeds).
type Refused = Box<Response>;

/// The publisher a request's bearer token stands for.
fn caller(s: &AppState, headers: &HeaderMap) -> Result<Publisher, Refused> {
    let Some(w) = s.writer.as_ref() else {
        return Err(Box::new(error(
            StatusCode::FORBIDDEN,
            "This hub is read-only, so it takes no tokens.",
        )));
    };
    if w.tokens.check(headers).is_some() {
        return Ok(Publisher::Cli);
    }
    if let Some(client) = w.clients.authenticate(headers) {
        return Ok(Publisher::Agent {
            machine: client.machine,
        });
    }
    Err(Box::new(error(
        StatusCode::UNAUTHORIZED,
        "Send your CLI token (`mixtaped login`) or this machine's client token as a Bearer token.",
    )))
}

impl FromRequestParts<AppState> for Caller {
    type Rejection = Response;

    fn from_request_parts(
        parts: &mut Parts,
        s: &AppState,
    ) -> impl Future<Output = Result<Self, Response>> + Send {
        std::future::ready(caller(s, &parts.headers).map(Self).map_err(|r| *r))
    }
}

/// The owner's CLI token, and nothing else: a machine's client token is refused with
/// `403`, before the body is read.
pub(crate) struct OwnerCli;

impl FromRequestParts<AppState> for OwnerCli {
    type Rejection = Response;

    fn from_request_parts(
        parts: &mut Parts,
        s: &AppState,
    ) -> impl Future<Output = Result<Self, Response>> + Send {
        let checked = match caller(s, &parts.headers) {
            Ok(Publisher::Cli | Publisher::Owner) => Ok(Self),
            Ok(Publisher::Agent { .. }) => Err(error(
                StatusCode::FORBIDDEN,
                "Agents can't change who sees an artifact, share it, manage domains or delete it; ask the owner to do it in the hub or with the CLI token.",
            )),
            Err(r) => Err(*r),
        };
        std::future::ready(checked)
    }
}

fn store(s: &AppState) -> Result<Arc<dyn ArtifactStore>, Refused> {
    active(s).ok_or_else(|| Box::new(error(StatusCode::NOT_FOUND, "Artifacts is off.")))
}

/// The store and the artifact a route's `{slug}` names.
fn site(s: &AppState, raw: &str) -> Result<(Arc<dyn ArtifactStore>, SiteSlug), Refused> {
    let st = store(s)?;
    let slug = SiteSlug::new(raw).map_err(|e| Box::new(error(StatusCode::NOT_FOUND, &e.0)))?;
    Ok((st, slug))
}

/// JSON, or the store's refusal as JSON with a status that says what kind.
fn answer<T: Serialize>(r: Result<T, StoreError>) -> Response {
    match r {
        Ok(v) => Json(v).into_response(),
        Err(e) => json_error(e),
    }
}

/// The artifact `by` may read (not deleted), or why not.
fn readable(
    st: &dyn ArtifactStore,
    by: &Publisher,
    slug: &SiteSlug,
) -> Result<mixtape_core::artifacts::Artifact, StoreError> {
    let a = st.get(slug)?;
    policy::may(by, Action::Read, a.as_ref(), 0)?;
    a.ok_or(StoreError::NotFound)
}

fn live_shares(st: &dyn ArtifactStore, slug: &SiteSlug) -> Result<usize, StoreError> {
    let t = now();
    Ok(st.shares(slug)?.iter().filter(|l| l.live(t)).count())
}

// ---------------------------------------------------------------- machines and agents

/// The index's `ETag` matches what the machine holds.
fn not_modified(headers: &HeaderMap, etag: &str) -> bool {
    headers
        .get_all(header::IF_NONE_MATCH)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|v| v.split(','))
        .any(|t| {
            let t = t.trim();
            t == "*" || t.trim_start_matches("W/") == etag
        })
}

/// `GET /api/artifacts/index`: every artifact not deleted, its live and preview version.
/// Its `ETag` is the store's generation, so a machine whose mirror is current gets `304`.
async fn index(State(s): State<AppState>, Caller(_): Caller, headers: HeaderMap) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let etag = format!("\"{}\"", st.generation());
    let tag = HeaderValue::from_str(&etag).ok();
    if not_modified(&headers, &etag) {
        let mut res = StatusCode::NOT_MODIFIED.into_response();
        if let Some(t) = tag {
            res.headers_mut().insert(header::ETAG, t);
        }
        return res;
    }
    let built = blocking(move || {
        let mut artifacts = Vec::new();
        for a in st.list(false)? {
            let shares = live_shares(st.as_ref(), &a.slug)?;
            artifacts.push(ArtifactSummary::of(&a, shares));
        }
        Ok(ArtifactIndex {
            artifacts,
            usage_bytes: st.usage_bytes(),
            quota_bytes: st.quota_bytes(),
        })
    })
    .await;
    let mut res = answer(built);
    if res.status() == StatusCode::OK {
        if let Some(t) = tag {
            res.headers_mut().insert(header::ETAG, t);
        }
        res.headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-cache"));
    }
    res
}

#[derive(Serialize)]
struct VersionRow {
    version: VersionNo,
    message: String,
    by: Publisher,
    at: u64,
    total_bytes: u64,
    new_bytes: u64,
    files: usize,
}

/// `GET /api/artifacts/{slug}`: the artifact, its live share links' count and its
/// versions, newest first.
async fn show(State(s): State<AppState>, Caller(by): Caller, Path(raw): Path<String>) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    let rt = Arc::clone(&s.artifact_rt);
    answer(
        blocking(move || {
            let a = readable(st.as_ref(), &by, &slug)?;
            let mut versions = Vec::new();
            for n in (1..=a.latest).rev().take(VERSIONS_LISTED as usize) {
                let Some(v) = VersionNo::new(n) else { continue };
                if let Some(m) = rt.manifests.get(st.as_ref(), &slug, v)? {
                    versions.push(VersionRow {
                        version: v,
                        message: m.message.clone(),
                        by: m.by.clone(),
                        at: m.at,
                        total_bytes: m.total_bytes,
                        new_bytes: m.new_bytes,
                        files: m.files.len(),
                    });
                }
            }
            let shares = live_shares(st.as_ref(), &slug)?;
            Ok(json!({ "artifact": a, "shares": shares, "versions": versions }))
        })
        .await,
    )
}

/// `GET /api/artifacts/{slug}/v/{n}`: one version's manifest.
async fn manifest(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path((raw, n)): Path<(String, u32)>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    let Some(v) = VersionNo::new(n) else {
        return error(StatusCode::NOT_FOUND, "There is no version 0.");
    };
    let rt = Arc::clone(&s.artifact_rt);
    answer(
        blocking(move || {
            readable(st.as_ref(), &by, &slug)?;
            rt.manifests
                .get(st.as_ref(), &slug, v)?
                .map(|m| (*m).clone())
                .ok_or(StoreError::NotFound)
        })
        .await,
    )
}

/// `GET /api/artifacts/blob/{sha}`: a blob some version of an artifact not deleted names,
/// and no other. Immutable, so cached for good; never compressed again.
async fn blob(State(s): State<AppState>, Caller(_): Caller, Path(sha): Path<String>) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let Ok(id) = BlobId::parse(&sha) else {
        return error(StatusCode::NOT_FOUND, "That isn't a SHA-256.");
    };
    let rt = Arc::clone(&s.artifact_rt);
    let st2 = Arc::clone(&st);
    let size =
        match blocking(move || Ok(artifacts::live_blobs(&rt, st2.as_ref())?.get(&id).copied()))
            .await
        {
            Ok(Some(size)) => size,
            Ok(None) => return error(StatusCode::NOT_FOUND, "No version names that blob."),
            Err(e) => return json_error(e),
        };
    let mut res = serve::stream_blob(st, id, size).into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/octet-stream"),
    );
    h.insert(header::CONTENT_LENGTH, HeaderValue::from(size));
    h.insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static("private, max-age=31536000, immutable"),
    );
    h.insert(
        header::CONTENT_DISPOSITION,
        HeaderValue::from_static("attachment"),
    );
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    if let Ok(tag) = HeaderValue::from_str(&format!("\"{}\"", id.hex())) {
        h.insert(header::ETAG, tag);
    }
    res.extensions_mut().insert(NoCompress);
    res.extensions_mut().insert(Immutable);
    res
}

/// `POST /api/artifacts/{slug}/publish/start`: step 1 of a publish (the slug in the path
/// wins over the body's).
async fn start(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Json(mut req): Json<PublishStart>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    req.slug = slug.to_string();
    answer(blocking(move || st.start(&by, req)).await)
}

/// `PUT /api/artifacts/{slug}/draft/{id}/blob/{sha}`: one file's bytes, refused unless
/// they hash to `sha`.
async fn put_blob(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path((_, _, sha)): Path<(String, String, String)>,
    body: Bytes,
) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let Ok(expected) = BlobId::parse(&sha) else {
        return json_error(StoreError::Invalid("That isn't a SHA-256.".into()));
    };
    answer(
        blocking(move || {
            st.put_blob(&by, Some(&expected), limits::MAX_FILE_BYTES, &mut &body[..])
                .map(|id| json!({ "sha256": id.hex() }))
        })
        .await,
    )
}

/// `POST /api/artifacts/{slug}/draft/{id}/finish`: the secret scan, the quota and the
/// policy, then the version.
async fn finish(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path((raw, draft)): Path<(String, String)>,
) -> Response {
    let (st, _) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(blocking(move || st.finish(&by, PublishFinish { draft })).await)
}

#[derive(Deserialize, Default)]
pub(crate) struct ZipQuery {
    #[serde(default)]
    title: Option<String>,
    #[serde(default)]
    message: Option<String>,
    #[serde(default)]
    target: Option<Target>,
}

/// `POST /api/artifacts/{slug}/zip`: a whole version as one `.zip`.
async fn zip(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Query(q): Query<ZipQuery>,
    body: Bytes,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    let title = q.title.filter(|t| !t.trim().is_empty());
    let message = q
        .message
        .filter(|m| !m.trim().is_empty())
        .unwrap_or_else(|| "Uploaded a .zip".to_owned());
    let target = q.target.unwrap_or_default();
    answer(
        blocking(move || {
            artifacts::publish_zip(
                st.as_ref(),
                &by,
                (slug.to_string(), title, message),
                target,
                &body,
            )
        })
        .await,
    )
}

/// `POST /api/artifacts/{slug}/promote`: makes a version live (an agent only where nobody
/// else looks).
async fn promote(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Json(p): Json<Promote>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(blocking(move || st.promote(&by, &slug, p.version)).await)
}

#[derive(Deserialize, Default)]
pub(crate) struct CommentsQuery {
    #[serde(default)]
    version: Option<u32>,
    #[serde(default)]
    unresolved: Option<bool>,
}

/// `GET /api/artifacts/{slug}/comments[?version=N&unresolved=true]`.
async fn comments(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Query(q): Query<CommentsQuery>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            readable(st.as_ref(), &by, &slug)?;
            let list: Vec<_> = st
                .comments(&slug)?
                .into_iter()
                .filter(|c| q.version.is_none_or(|v| c.version.get() == v))
                .filter(|c| !q.unresolved.unwrap_or(false) || !c.resolved)
                .collect();
            Ok(json!({ "comments": list }))
        })
        .await,
    )
}

/// A new comment or reply, or a comment resolved (`resolve`) or reopened.
#[derive(Deserialize)]
pub(crate) struct CommentRequest {
    #[serde(default)]
    version: Option<VersionNo>,
    #[serde(default)]
    path: Option<String>,
    #[serde(default)]
    body: String,
    #[serde(default)]
    reply_to: Option<String>,
    #[serde(default)]
    resolve: Option<String>,
    #[serde(default)]
    resolved: Option<bool>,
}

/// `POST /api/artifacts/{slug}/comments`. A reply without a version takes its comment's.
async fn comment(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Json(c): Json<CommentRequest>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            if let Some(id) = c.resolve {
                let on = c.resolved.unwrap_or(true);
                st.resolve_comment(&by, &slug, &id, on)?;
                return Ok(json!({ "ok": true, "id": id, "resolved": on }));
            }
            let (version, path) = match (&c.reply_to, c.version) {
                (_, Some(v)) => (v, c.path),
                (Some(r), None) => {
                    let parent = st
                        .comments(&slug)?
                        .into_iter()
                        .find(|x| &x.id == r)
                        .ok_or_else(|| {
                            StoreError::Invalid("That comment isn't there any more.".into())
                        })?;
                    (
                        parent.version,
                        c.path.or_else(|| parent.path.map(|p| p.to_string())),
                    )
                }
                (None, None) => return Err(StoreError::Invalid("Pick a version.".into())),
            };
            let made = st.add_comment(
                &by,
                &slug,
                NewComment {
                    version,
                    path,
                    body: c.body,
                    reply_to: c.reply_to,
                },
            )?;
            serde_json::to_value(made).map_err(|e| StoreError::Io(e.to_string()))
        })
        .await,
    )
}

#[derive(Deserialize, Default)]
pub(crate) struct ExportQuery {
    #[serde(default)]
    v: Option<u32>,
}

/// `GET /api/artifacts/{slug}/export.zip[?v=N]`.
async fn export(
    State(s): State<AppState>,
    Caller(by): Caller,
    Path(raw): Path<String>,
    Query(q): Query<ExportQuery>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    let st2 = Arc::clone(&st);
    let s2 = slug.clone();
    if let Err(e) = blocking(move || readable(st2.as_ref(), &by, &s2)).await {
        return json_error(e);
    }
    match artifacts::export_zip(Arc::clone(&s.artifact_rt), st, slug, q.v).await {
        Ok(r) => r,
        Err(e) => e.into_response(),
    }
}

// ---------------------------------------------------------------- the owner's CLI only

fn needs_listener(s: &AppState, what: &str) -> Option<Response> {
    (!s.artifact_rt.config.listener()).then(|| {
        error(
            StatusCode::CONFLICT,
            &format!("{what} need the public listener: set artifact_bind in hub.toml."),
        )
    })
}

#[derive(Deserialize)]
pub(crate) struct VisibilityRequest {
    visibility: Visibility,
}

/// `POST /api/admin/artifacts/{slug}/visibility`.
async fn visibility(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path(raw): Path<String>,
    Json(v): Json<VisibilityRequest>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    if v.visibility == Visibility::Public
        && let Some(r) = needs_listener(&s, "Public artifacts")
    {
        return r;
    }
    answer(blocking(move || st.set_visibility(&Publisher::Cli, &slug, v.visibility)).await)
}

/// A share link as the CLI lists it: never its token or password hash.
#[derive(Serialize)]
struct ShareView {
    id: String,
    label: String,
    version: Option<VersionNo>,
    expires_at: Option<u64>,
    password: bool,
    created_at: u64,
    revoked: bool,
    live: bool,
}

impl ShareView {
    fn of(l: &ShareLink, t: u64) -> Self {
        Self {
            id: l.id.clone(),
            label: l.label.clone(),
            version: l.version,
            expires_at: l.expires_at,
            password: l.password.is_some(),
            created_at: l.created_at,
            revoked: l.revoked,
            live: l.live(t),
        }
    }
}

/// `GET /api/admin/artifacts/{slug}/shares`.
async fn shares(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path(raw): Path<String>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            readable(st.as_ref(), &Publisher::Cli, &slug)?;
            let t = now();
            let list: Vec<ShareView> = st
                .shares(&slug)?
                .iter()
                .map(|l| ShareView::of(l, t))
                .collect();
            Ok(json!({ "shares": list }))
        })
        .await,
    )
}

#[derive(Deserialize)]
pub(crate) struct ShareRequest {
    #[serde(default)]
    label: String,
    #[serde(default)]
    version: Option<VersionNo>,
    /// `1d`, `7d`, `30d`, a number of days, or `never` (the default).
    #[serde(default)]
    expires: Option<String>,
    #[serde(default)]
    password: Option<String>,
}

/// Days from `1d`, `7d`, `30d`, `12` or `never`.
fn days(raw: Option<&str>) -> Result<Option<u64>, String> {
    match raw.map(str::trim) {
        None | Some("" | "never") => Ok(None),
        Some(d) => d
            .strip_suffix('d')
            .unwrap_or(d)
            .parse::<u64>()
            .ok()
            .filter(|n| (1..=365).contains(n))
            .map(Some)
            .ok_or_else(|| "A link expires in 1 to 365 days (1d, 7d, 30d) or never.".to_owned()),
    }
}

/// `POST /api/admin/artifacts/{slug}/shares`: the link's URL is in this answer only.
async fn share_create(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path(raw): Path<String>,
    Json(r): Json<ShareRequest>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    if let Some(r) = needs_listener(&s, "Share links") {
        return r;
    }
    let days = match days(r.expires.as_deref()) {
        Ok(d) => d,
        Err(m) => return error(StatusCode::BAD_REQUEST, &m),
    };
    let want = share::NewLink {
        label: r.label,
        version: r.version,
        days,
        password: r.password,
    };
    match share::create(&s, st, Publisher::Cli, slug, want).await {
        Ok(Ok((link, url))) => Json(json!({
            "share": ShareView::of(&link, now()),
            "url": url,
        }))
        .into_response(),
        Ok(Err(e)) => json_error(e),
        Err(crate::AppError::Bad(m)) => error(StatusCode::BAD_REQUEST, &m),
        Err(e) => e.into_response(),
    }
}

/// `POST /api/admin/artifacts/{slug}/shares/{id}/revoke`.
async fn share_revoke(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path((raw, id)): Path<(String, String)>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            st.revoke_share(&Publisher::Cli, &slug, &id)
                .map(|()| json!({ "ok": true, "revoked": id }))
        })
        .await,
    )
}

/// `POST /api/admin/artifacts/{slug}/delete`: to Recently deleted, for 30 days.
async fn delete(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path(raw): Path<String>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            st.delete(&Publisher::Cli, &slug)
                .map(|()| json!({ "ok": true }))
        })
        .await,
    )
}

/// `POST /api/admin/artifacts/{slug}/restore`.
async fn restore(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Path(raw): Path<String>,
) -> Response {
    let (st, slug) = match site(&s, &raw) {
        Ok(x) => x,
        Err(r) => return *r,
    };
    answer(
        blocking(move || {
            st.restore(&Publisher::Cli, &slug)
                .map(|()| json!({ "ok": true }))
        })
        .await,
    )
}

/// A domain with the DNS records it needs.
fn domain_view(d: &Domain) -> serde_json::Value {
    let records: Vec<_> = domains::records(d)
        .into_iter()
        .map(|(kind, name, value)| json!({ "type": kind, "name": name, "value": value }))
        .collect();
    json!({
        "name": d.name.display(),
        "status": d.status,
        "target": d.target,
        "checked_at": d.checked_at,
        "records": records,
    })
}

/// `GET /api/admin/artifacts/domains`.
async fn domains_list(State(s): State<AppState>, OwnerCli: OwnerCli) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let listener = s.artifact_rt.config.listener();
    answer(
        blocking(move || {
            let all: Vec<_> = st.domains()?.iter().map(domain_view).collect();
            Ok(json!({ "domains": all, "listener": listener }))
        })
        .await,
    )
}

#[derive(Deserialize)]
pub(crate) struct DomainRequest {
    name: String,
    /// A slug, or `all` (the default) for every public artifact.
    #[serde(default)]
    target: String,
}

/// `POST /api/admin/artifacts/domains`: adds a domain, waiting for its DNS record.
async fn domain_add(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Json(r): Json<DomainRequest>,
) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    if let Some(r) = needs_listener(&s, "Domains") {
        return r;
    }
    let own = domains::own_hosts(&s);
    match domains::add(st, Publisher::Cli, (&r.name, &r.target), &own).await {
        Ok(Ok(d)) => Json(domain_view(&d)).into_response(),
        Ok(Err(e)) => json_error(e),
        Err(crate::AppError::Bad(m)) => error(StatusCode::BAD_REQUEST, &m),
        Err(e) => e.into_response(),
    }
}

/// `POST /api/admin/artifacts/domains/check`: DNS, then the routing probe.
async fn domain_check(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Json(r): Json<DomainRequest>,
) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    if let Some(r) = needs_listener(&s, "Domains") {
        return r;
    }
    match domains::recheck(
        s.artifact_rt.config.dns_resolver,
        st,
        Publisher::Cli,
        &r.name,
    )
    .await
    {
        Ok(Ok(d)) => Json(domain_view(&d)).into_response(),
        Ok(Err(e)) => json_error(e),
        Err(e) => e.into_response(),
    }
}

/// `POST /api/admin/artifacts/domains/attach`: what an exact domain serves.
async fn domain_attach(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Json(r): Json<DomainRequest>,
) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    if let Some(r) = needs_listener(&s, "Domains") {
        return r;
    }
    let target = match domains::target_of(r.target.trim()) {
        Ok(t) => t,
        Err(m) => return error(StatusCode::BAD_REQUEST, &m),
    };
    let name = r.name.trim().to_owned();
    answer(
        blocking(move || {
            st.attach_domain(&Publisher::Cli, &name, target)
                .map(|()| json!({ "ok": true }))
        })
        .await,
    )
}

/// `POST /api/admin/artifacts/domains/remove`.
async fn domain_remove(
    State(s): State<AppState>,
    OwnerCli: OwnerCli,
    Json(r): Json<DomainRequest>,
) -> Response {
    let st = match store(&s) {
        Ok(st) => st,
        Err(r) => return *r,
    };
    let name = r.name.trim().to_owned();
    answer(
        blocking(move || {
            st.remove_domain(&Publisher::Cli, &name)
                .map(|()| json!({ "ok": true }))
        })
        .await,
    )
}

#[derive(Deserialize)]
pub(crate) struct SwitchRequest {
    enabled: bool,
}

/// `POST /api/admin/settings/artifacts`: turns Artifacts on or off, as one commit to the
/// knowledge repo (`mixtape/artifacts.toml`) that background sync sends to machines like
/// any save. Answers on a hub with a store whether Artifacts is on or not.
async fn switch(
    State(s): State<AppState>,
    Cli { w, auth }: Cli,
    Json(r): Json<SwitchRequest>,
) -> Response {
    if s.artifacts.is_none() {
        return error(StatusCode::NOT_FOUND, "This hub has no artifact store.");
    }
    match settings::set_enabled(&s, Actor::Cli(&auth), r.enabled).await {
        Ok(outcome) => admin_api::saved(&s, &w, &outcome, vec![ARTIFACTS_FILE.to_owned()]).await,
        Err(e) => admin_api::change_error(e),
    }
}
