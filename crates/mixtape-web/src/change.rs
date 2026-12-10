//! The hub's side of a change that touches more than a single edited file: the passkey
//! session and CSRF check, then the one commit pipeline both front ends share
//! ([`mixtape_fs::change::run`]: the git lock, `main` for projects, clean paths, one commit
//! per repo, everything put back on failure), and the answer to the page.

use std::borrow::Cow;
use std::path::PathBuf;
use std::sync::Arc;

use axum::Json;
use axum::body::Bytes;
use axum::extract::{Form, FromRequest, FromRequestParts, Request};
use axum::http::{HeaderMap, StatusCode};
use axum::response::{Html, IntoResponse, Redirect, Response};
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::catalog::{PLACEMENTS_FILE, Placements};
use serde::Serialize;

pub(crate) use mixtape_fs::change::{Apply, Outcome, RepoChange, rewrite_placements};

use crate::auth::safe_next;
use crate::edit::{Writer, csrf_header, forbidden, wants_json};
use crate::tokens::CliAuth;
use crate::{AppError, AppState};

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum ChangeError {
    /// The hub is read-only (no writer configured).
    ReadOnly,
    /// No session, a stale CSRF token or a cross-origin request.
    Forbidden,
    /// A rule refused it or it failed; the sentence says why and what (if anything) was
    /// kept.
    Refused(String),
}

/// Refuses text that holds a key, token or password, naming the line and never repeating
/// it: secrets never go in git. Every editor's save of a skill, a skill's file, an
/// instruction file, a memory note or a subagent calls it, as hooks (`hook_ops`),
/// `mcp.toml`, the CLI, the MCP server and proposals do; the detector is
/// [`mixtape_core::catalog::secret::secret_line`], the one there is.
pub(crate) fn no_secret(what: &str, text: &str) -> Result<(), String> {
    match mixtape_core::catalog::secret::secret_line(text) {
        None => Ok(()),
        Some(line) => Err(format!(
            "Line {line} of {what} looks like a key, token or password, so it wasn't saved: secrets never go in git. Read it from an environment variable instead."
        )),
    }
}

#[derive(Serialize)]
struct ErrorJson<'a> {
    error: &'a str,
}

/// Builds a JSON `{ "error": message }` response with `status`.
#[must_use]
pub(crate) fn json_error(status: StatusCode, message: &str) -> Response {
    (status, Json(ErrorJson { error: message })).into_response()
}

/// Renders an Askama template as an `Html` HTTP `Response`.
pub(crate) fn render_html<T: askama::Template>(tpl: T) -> Result<Response, AppError> {
    Ok(Html(tpl.render()?).into_response())
}

/// Renders an Askama template as an `Html` HTTP `Response` with an explicit status code.
pub(crate) fn render_html_status<T: askama::Template>(
    status: StatusCode,
    tpl: T,
) -> Result<Response, AppError> {
    Ok((status, Html(tpl.render()?)).into_response())
}

impl ChangeError {
    /// The response for a refused change. The page script gets JSON `{error}` (and shows
    /// it in place, without posting again); a plain form post gets text.
    pub(crate) fn into_response(self, headers: &HeaderMap) -> Response {
        let (status, msg) = match &self {
            Self::ReadOnly => (StatusCode::NOT_FOUND, "This hub is read-only."),
            Self::Forbidden => (
                StatusCode::FORBIDDEN,
                "Your session ended. Sign in again; nothing changed.",
            ),
            Self::Refused(m) => (StatusCode::CONFLICT, m.as_str()),
        };
        if wants_json(headers) {
            return json_error(status, msg);
        }
        match self {
            Self::Forbidden => forbidden("Your session ended. Sign in again; nothing changed.\n"),
            _ => (status, format!("{msg}\n")).into_response(),
        }
    }
}

/// Checks the hub can write and the request carries a live session and its CSRF token
/// from this origin. Handlers get it through [`Owner`]; a change checks it again in
/// [`commit_as`].
pub(crate) fn authorise(s: &AppState, headers: &HeaderMap, csrf: &str) -> Result<(), ChangeError> {
    match &s.writer {
        None => Err(ChangeError::ReadOnly),
        Some(w) if w.authorised(headers, csrf) => Ok(()),
        Some(_) => Err(ChangeError::Forbidden),
    }
}

/// Where a request's CSRF token is: a form's `csrf` field, or the `X-Mixtape-CSRF` header
/// a page script sends with JSON.
pub(crate) trait Csrf {
    fn csrf<'a>(&'a self, headers: &'a HeaderMap) -> Cow<'a, str>;
}

/// A form that carries the CSRF token in its `csrf` field.
pub(crate) trait CsrfField {
    fn csrf_field(&self) -> &str;
}

impl<F: CsrfField> Csrf for Form<F> {
    fn csrf<'a>(&'a self, _: &'a HeaderMap) -> Cow<'a, str> {
        Cow::Borrowed(self.0.csrf_field())
    }
}

impl<T> Csrf for Json<T> {
    fn csrf<'a>(&'a self, headers: &'a HeaderMap) -> Cow<'a, str> {
        Cow::Borrowed(csrf_header(headers))
    }
}

/// A body read as it is: the header's token, or else a form's `csrf` field (a Lock button
/// posts a plain form; the page script sends the header).
impl Csrf for Bytes {
    fn csrf<'a>(&'a self, headers: &'a HeaderMap) -> Cow<'a, str> {
        let header = csrf_header(headers);
        if !header.is_empty() {
            return Cow::Borrowed(header);
        }
        form_urlencoded::parse(self)
            .find(|(k, _)| k == "csrf")
            .map_or(Cow::Borrowed(""), |(_, v)| v)
    }
}

/// A form read as its fields in order (one with repeated names).
impl CsrfField for Vec<(String, String)> {
    fn csrf_field(&self) -> &str {
        self.iter()
            .find(|(k, _)| k == "csrf")
            .map_or("", |(_, v)| v.as_str())
    }
}

/// Implements [`CsrfField`] for forms whose token is their `csrf` field.
macro_rules! csrf_field {
    ($($form:ty),+ $(,)?) => {
        $(impl $crate::change::CsrfField for $form {
            fn csrf_field(&self) -> &str {
                &self.csrf
            }
        })+
    };
}
pub(crate) use csrf_field;

/// Defines a `#[derive(Deserialize)]` form struct carrying `csrf: String` (defaulted)
/// plus any extra fields, and implements [`CsrfField`] for it.
macro_rules! csrf_form {
    (
        $(#[$meta:meta])*
        $vis:vis struct $name:ident {
            $(
                $(#[$fmeta:meta])*
                $fvis:vis $field:ident : $ty:ty
            ),* $(,)?
        }
    ) => {
        $(#[$meta])*
        #[derive(serde::Deserialize)]
        $vis struct $name {
            #[serde(default)]
            pub(crate) csrf: String,
            $(
                $(#[$fmeta])*
                $fvis $field: $ty,
            )*
        }
        $crate::change::csrf_field!($name);
    };
}
pub(crate) use csrf_form;

csrf_form! {
    /// Reusable form carrying only the CSRF token.
    pub(crate) struct CsrfOnly {}
}

/// A form body read by its own parser ([`FormText`]), for forms `Form` can't read (one
/// with repeated names).
pub(crate) struct Parsed<T>(pub T);

/// A form that parses its own `application/x-www-form-urlencoded` text.
pub(crate) trait FormText {
    fn parse(text: &str) -> Self;
}

impl<T: FormText + Send> FromRequest<AppState> for Parsed<T> {
    type Rejection = Response;

    async fn from_request(req: Request, s: &AppState) -> Result<Self, Response> {
        let text = String::from_request(req, s)
            .await
            .map_err(IntoResponse::into_response)?;
        Ok(Self(T::parse(&text)))
    }
}

impl<T: CsrfField> Csrf for Parsed<T> {
    fn csrf<'a>(&'a self, _: &'a HeaderMap) -> Cow<'a, str> {
        Cow::Borrowed(self.0.csrf_field())
    }
}

/// A signed-in owner's page request: requires a writable hub (`404` otherwise) and a live
/// passkey session (else redirects to `/signin?next=<uri>`).
pub(crate) struct SignedIn {
    pub w: Arc<Writer>,
}

impl FromRequestParts<AppState> for SignedIn {
    type Rejection = Response;

    fn from_request_parts(
        parts: &mut axum::http::request::Parts,
        s: &AppState,
    ) -> impl Future<Output = Result<Self, Response>> + Send {
        let res = match s.writer.clone() {
            None => Err(AppError::NotFound.into_response()),
            Some(w) if w.auth.session(&parts.headers).is_none() => {
                let here = parts.uri.path_and_query().map_or("/", |pq| pq.as_str());
                Err(Redirect::to(&crate::auth::signin_href(here)).into_response())
            }
            Some(w) => Ok(Self { w }),
        };
        std::future::ready(res)
    }
}

/// A request from the owner: the hub can write, and the request carries a live passkey
/// session and its CSRF token from this origin. A handler that changes something takes
/// its body through this extractor, so it can't run, read the store or check the form for
/// a signed-out or cross-origin post. Refused: `404` on a read-only hub, `403` otherwise
/// (`{error}` JSON for the page script), as [`ChangeError::into_response`] answers.
pub(crate) struct Owner<E> {
    pub w: Arc<Writer>,
    /// The session's id for flows bound to it (its CSRF secret, as `auth` keeps it).
    pub session: String,
    pub body: E,
}

impl<E> Owner<E> {
    /// The hashed session key for this owner's live session (used for grants & verification).
    pub(crate) fn session_key(&self, headers: &HeaderMap) -> Option<String> {
        self.w.auth.session_key(headers)
    }

    /// Consumes a single-use passkey confirmation grant bound to this session and `action`.
    pub(crate) fn use_grant(&self, headers: &HeaderMap, grant: &str, action: &str) -> bool {
        self.session_key(headers)
            .is_some_and(|key| self.w.auth.use_grant(grant, &key, action))
    }

    /// Requires a single-use passkey confirmation grant for `action`, else returns `AppError::Bad`.
    pub(crate) fn require_grant(
        &self,
        headers: &HeaderMap,
        grant: &str,
        action: &str,
    ) -> Result<(), AppError> {
        if self.use_grant(headers, grant, action) {
            Ok(())
        } else {
            Err(AppError::Bad(
                "That needs a fresh passkey tap. Try again.".into(),
            ))
        }
    }
}

impl<E> FromRequest<AppState> for Owner<E>
where
    E: FromRequest<AppState> + Csrf + Send,
{
    type Rejection = Response;

    async fn from_request(req: Request, s: &AppState) -> Result<Self, Response> {
        let headers = req.headers().clone();
        let Some(w) = s.writer.clone() else {
            return Err(ChangeError::ReadOnly.into_response(&headers));
        };
        let body = E::from_request(req, s)
            .await
            .map_err(IntoResponse::into_response)?;
        let session = crate::auth::same_origin(&headers, &w.origin)
            .then(|| w.auth.session(&headers))
            .flatten()
            .filter(|sess| crate::auth::csrf_matches(&sess.csrf, &body.csrf(&headers)))
            .map(|sess| sess.csrf);
        let Some(session) = session else {
            tracing::warn!(
                "change refused: origin {:?}, signed in {}",
                headers.get(axum::http::header::ORIGIN),
                w.auth.session(&headers).is_some()
            );
            return Err(ChangeError::Forbidden.into_response(&headers));
        };
        Ok(Self { w, session, body })
    }
}

/// The answer to a change's form that can't go ahead before the change starts (a field
/// is missing or names something Mixtape doesn't know). The page script gets JSON `{error}`,
/// which it shows in place instead of posting the form again; a plain post gets the usual
/// error page.
pub(crate) fn form_error(headers: &HeaderMap, e: AppError) -> Response {
    if !wants_json(headers) {
        return e.into_response();
    }
    let (status, msg) = match &e {
        AppError::Bad(m) => (StatusCode::BAD_REQUEST, m.as_str()),
        AppError::NotFound => (
            StatusCode::NOT_FOUND,
            "That isn't in Mixtape any more. Nothing changed.",
        ),
        AppError::Internal => (
            StatusCode::INTERNAL_SERVER_ERROR,
            "Something went wrong. Nothing changed.",
        ),
    };
    json_error(status, msg)
}

/// Who makes a change, and how the hub knows it is them. Every write goes through
/// [`commit_as`] with one of these; what each may do differs only in the commit's trailer,
/// whether project repos are pushed, and (afterwards, in the caller) whether background
/// sync may send it.
#[derive(Clone, Copy)]
pub(crate) enum Actor<'a> {
    /// The owner in the hub's pages: a passkey session and its CSRF token, same origin.
    Owner {
        headers: &'a HeaderMap,
        csrf: &'a str,
    },
    /// The owner's CLI (`mxtp`) with a CLI token `admin_api` checked. A [`CliAuth`]
    /// comes only from `CliTokens::check`, so this can't be had without the token.
    /// Commits carry `Mixtape-Change: cli`.
    Cli(&'a CliAuth),
    /// An agent on a paired machine, through the built-in MCP server with that machine's
    /// gateway token. Commits carry `Mixtape-Change: mcp` and never push a project repo.
    /// While background sync is on it sends them like any other save under the owner's
    /// signed delegation (decision 0108); paused, they wait for the owner to resume. What an
    /// agent may write is narrower than the owner's: no hook or execute bit of its own,
    /// nothing the content scanner flags (decision 0109, `core_mcp::write`). It may bring in
    /// what the hub found outside Mixtape, by id, as it is (`core_mcp::review`).
    Agent { machine: &'a str },
}

impl Actor<'_> {
    /// The owner's session for a page, the token's proof for the CLI, the gateway's check
    /// for an agent; each needs a hub that can write.
    pub(crate) fn authorise(self, s: &AppState) -> Result<(), ChangeError> {
        match self {
            Self::Owner { headers, csrf } => authorise(s, headers, csrf),
            Self::Cli(_) | Self::Agent { .. } => {
                s.writer.as_ref().map(|_| ()).ok_or(ChangeError::ReadOnly)
            }
        }
    }

    /// The commit message this actor's change carries.
    fn message(self, message: &str) -> String {
        match self {
            Self::Owner { .. } => message.to_owned(),
            Self::Cli(auth) => mixtape_git::with_cli_trailer(message, &auth.id),
            Self::Agent { machine } => mixtape_git::with_mcp_trailer(message, machine),
        }
    }
}

/// Checks the session, then runs `apply` and commits `repos`, following the rules above.
pub(crate) async fn commit_change(
    s: &AppState,
    headers: &HeaderMap,
    csrf: &str,
    repos: Vec<RepoChange>,
    apply: Apply,
) -> Result<Outcome, ChangeError> {
    commit_as(s, Actor::Owner { headers, csrf }, repos, apply).await
}

/// Checks `actor`, then runs `apply` and commits `repos` through the one pipeline
/// ([`mixtape_fs::change::run`]). The owner's saves (page or CLI) push project repos when
/// Settings says so; an agent's never do. Nothing here signs or sends an update.
pub(crate) async fn commit_as(
    s: &AppState,
    actor: Actor<'_>,
    mut repos: Vec<RepoChange>,
    apply: Apply,
) -> Result<Outcome, ChangeError> {
    actor.authorise(s)?;
    let w = Arc::clone(s.writer.as_ref().ok_or(ChangeError::ReadOnly)?);
    let push = !matches!(actor, Actor::Agent { .. }) && w.settings().push_after_save;
    for r in &mut repos {
        r.message = actor.message(&r.message);
    }
    let writer = Arc::clone(&w);
    let outcome = tokio::task::spawn_blocking(move || {
        mixtape_fs::change::run_with(&writer.git, push, &repos, apply, &|root| writer.repo(root))
            .map_err(ChangeError::Refused)
    })
    .await
    .unwrap_or_else(|_| {
        Err(ChangeError::Refused(
            "The change stopped unexpectedly.".to_owned(),
        ))
    });
    // Whatever happened, the next page should read the store as it now is.
    s.invalidate().await;
    outcome
}

/// Runs `apply` and commits `repos` for a clean, unflagged background skill auto-update.
///
/// Always carries the `Mixtape-Change: auto-update` trailer and never pushes automatically
/// without a passkey (a caller hook decides whether to release).
pub(crate) async fn commit_auto_update(
    s: &AppState,
    mut repos: Vec<RepoChange>,
    apply: Apply,
) -> Result<Outcome, ChangeError> {
    let w = Arc::clone(s.writer.as_ref().ok_or(ChangeError::ReadOnly)?);
    for r in &mut repos {
        r.message = mixtape_git::with_auto_update_trailer(&r.message);
    }
    let writer = Arc::clone(&w);
    let outcome = tokio::task::spawn_blocking(move || {
        mixtape_fs::change::run_with(&writer.git, false, &repos, apply, &|root| writer.repo(root))
            .map_err(ChangeError::Refused)
    })
    .await
    .unwrap_or_else(|_| {
        Err(ChangeError::Refused(
            "The auto-update stopped unexpectedly.".to_owned(),
        ))
    });
    s.invalidate().await;
    outcome
}

/// Changes `mixtape/placements.toml` alone, as one commit in the knowledge repo: the file
/// is read and written inside the change, under the git lock (see
/// [`mixtape_fs::change::rewrite_placements`]).
pub(crate) async fn edit_placements(
    s: &AppState,
    actor: Actor<'_>,
    message: String,
    edit: impl FnOnce(&mut Placements) -> Result<(), String> + Send + 'static,
) -> Result<Outcome, ChangeError> {
    let root = s.sources.knowledge.clone();
    let repos = vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: root.clone(),
        paths: vec![PathBuf::from(PLACEMENTS_FILE)],
        message,
    }];
    let apply: Apply = Box::new(move || rewrite_placements(&root, edit));
    commit_as(s, actor, repos, apply).await
}

/// The JSON answer to a change the page script posted (`Accept: application/json`).
/// A wire format read by two page scripts, so its flags stay plain booleans.
#[derive(Serialize)]
#[allow(clippy::struct_excessive_bools)]
pub(crate) struct Done {
    /// Always true: a refusal answers `{error}` with a failing status instead.
    pub ok: bool,
    /// Where a page without the background script goes next.
    pub next: String,
    /// The page should ask for the passkey tap that sends it (older pages read this).
    /// Always false since decision 0108: a save never asks for a tap; background sync
    /// sends it.
    pub send: bool,
    /// The same as `send`, by its name for the background script.
    pub needs_passkey: bool,
    /// Background sync is sending it to the machines (its update is signed; the push
    /// and the machines follow).
    pub sent: bool,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub update: Option<u64>,
    /// One line for the page's status pill.
    pub message: String,
    /// The parts of the page the script named (`X-Mixtape-Fragments`), drawn after the
    /// change, by element id ([`crate::fragments`]).
    #[serde(skip_serializing_if = "Option::is_none")]
    pub fragments: Option<std::collections::BTreeMap<String, String>>,
}

impl Done {
    /// A save that sends nothing by itself (settings, or a change outside Knowledge).
    pub(crate) fn saved(next: String) -> Self {
        Self::of(next, false, None)
    }

    fn of(next: String, sent: bool, update: Option<u64>) -> Self {
        let message = if sent {
            "Syncing to your machines".to_owned()
        } else {
            "Saved".to_owned()
        };
        Self {
            ok: true,
            next,
            send: false,
            needs_passkey: false,
            sent,
            update,
            message,
            fragments: None,
        }
    }
}

fn append_sent_param(next: &str) -> String {
    let (path, fragment) = match next.split_once('#') {
        Some((p, f)) => (p, format!("#{f}")),
        None => (next, String::new()),
    };
    let sep = if path.contains('?') { '&' } else { '?' };
    format!("{path}{sep}sent=1{fragment}")
}

/// Adds the flash parameters of an edit save (`saved=<sha>` and `pushed`/`pushfailed`/
/// `public`, or `unchanged`) to `next`, keeping any `#fragment` at the end.
fn with_flash(next: &str, outcome: &Outcome) -> String {
    let next = safe_next(next);
    let (path, fragment) = match next.split_once('#') {
        Some((p, f)) => (p.to_owned(), format!("#{f}")),
        None => (next.clone(), String::new()),
    };
    let sep = if path.contains('?') { '&' } else { '?' };
    let params = match outcome {
        Outcome::Committed { kinds, sha, pushed } => {
            let short = &sha[..sha.len().min(10)];
            let extra = match pushed {
                Some(true) => "&pushed=1",
                Some(false) => "&pushfailed=1",
                None if kinds.contains(&RepoKind::PublicSkills) => "&public=1",
                None => "",
            };
            format!("saved={short}{extra}")
        }
        Outcome::Unchanged => "unchanged=1".to_owned(),
    };
    format!("{path}{sep}{params}{fragment}")
}

/// What a save tells the page about syncing it: `(sent, update)`. The page script
/// (`json`) gets background sync's verdict as soon as its checks have one, and the push
/// runs after the answer ([`crate::distribute::worker`]). A plain form post leads to a new
/// page, which should show the update stored, so it waits for the round. Never a request
/// for a passkey tap: a change background sync can't send (sync paused, a new passkey
/// list) waits on Home, where the owner resumes or sends it (decision 0108).
pub(crate) async fn send_after_save(s: &AppState, json: bool) -> (bool, Option<u64>) {
    use crate::distribute::AutoReleaseOutcome;
    use crate::distribute::worker::{AfterSave, after_save};
    if json {
        return match after_save(s).await {
            AfterSave::Sending(n) => (true, Some(n)),
            // An earlier update is still pushing: the next round, already asked for,
            // carries this save, so it is on its way too (its number isn't known yet).
            AfterSave::Queued => (true, None),
            AfterSave::NeedsPasskey => (false, None),
        };
    }
    match crate::distribute::try_auto_release(s).await {
        AutoReleaseOutcome::Released(n) => (true, Some(n)),
        AutoReleaseOutcome::UpToDate => s
            .writer
            .as_ref()
            .and_then(|w| w.releases.numbers().last().copied())
            .map_or((false, None), |n| (true, Some(n))),
        _ => (false, None),
    }
}

/// The answer to a change: JSON [`Done`] for the page script (`sent` and `update` when
/// background sync signed it and is sending it), or a redirect without script.
pub(crate) async fn respond(
    s: &AppState,
    headers: &HeaderMap,
    outcome: &Outcome,
    next: &str,
) -> Response {
    answer(s, headers, outcome, next, wants_json(headers)).await
}

/// The answer to a local-only change on the hub machine (for example linking a project
/// skill in `.claude/skills` when `placements.toml` was already unchanged): carries fresh
/// fragments for the page script and redirects without `&unchanged=1` for plain forms.
pub(crate) async fn respond_local(s: &AppState, headers: &HeaderMap, next: &str) -> Response {
    let next = safe_next(next);
    if wants_json(headers) {
        let mut done = Done::saved(next);
        done.fragments = crate::fragments::render(s, headers).await;
        Json(done).into_response()
    } else {
        Redirect::to(&next).into_response()
    }
}

/// [`respond`] for the full-page editor's save: even the page script's answer waits for
/// background sync's round, since it goes on to a new page that should show the update
/// stored (`?sent=1`) rather than optimistically.
pub(crate) async fn respond_settled(
    s: &AppState,
    headers: &HeaderMap,
    outcome: &Outcome,
    next: &str,
) -> Response {
    answer(s, headers, outcome, next, false).await
}

async fn answer(
    s: &AppState,
    headers: &HeaderMap,
    outcome: &Outcome,
    next: &str,
    optimistic: bool,
) -> Response {
    let mut next = with_flash(next, outcome);
    let knowledge =
        matches!(outcome, Outcome::Committed { kinds, .. } if kinds.contains(&RepoKind::Knowledge));
    let (auto_sent, update) = if knowledge {
        send_after_save(s, optimistic).await
    } else {
        // A project or public skills commit: background sync looks at it too.
        if matches!(outcome, Outcome::Committed { .. }) {
            crate::distribute::worker::nudge(s);
        }
        (false, None)
    };
    if auto_sent {
        next = append_sent_param(&next);
    }
    if wants_json(headers) {
        let mut done = Done::of(next, auto_sent, update);
        done.fragments = crate::fragments::render(s, headers).await;
        Json(done).into_response()
    } else {
        Redirect::to(&next).into_response()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn flash_params_follow_edit_saves_and_stay_on_site() {
        let done = Outcome::Committed {
            kinds: vec![RepoKind::Knowledge],
            sha: "0123456789abcdef".to_owned(),
            pushed: None,
        };
        assert_eq!(
            with_flash("/skills#outside", &done),
            "/skills?saved=0123456789#outside"
        );
        assert_eq!(
            with_flash("/skills?scope=x", &Outcome::Unchanged),
            "/skills?scope=x&unchanged=1"
        );
        assert_eq!(
            with_flash("//evil.test", &Outcome::Unchanged),
            "/?unchanged=1"
        );
        let public = Outcome::Committed {
            kinds: vec![RepoKind::PublicSkills],
            sha: "ab".to_owned(),
            pushed: None,
        };
        assert_eq!(with_flash("/skills", &public), "/skills?saved=ab&public=1");
    }
}
