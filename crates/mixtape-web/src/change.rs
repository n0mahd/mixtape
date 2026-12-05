//! The hub's side of a change that touches more than a single edited file: the passkey
//! session and CSRF check, then the one commit pipeline both front ends share
//! ([`mixtape_fs::change::run`]: the git lock, `main` for projects, clean paths, one commit
//! per repo, everything put back on failure), and the answer to the page.

use std::path::PathBuf;
use std::sync::Arc;

use axum::Json;
use axum::http::{HeaderMap, StatusCode};
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::catalog::{PLACEMENTS_FILE, Placements};
use serde::Serialize;

pub(crate) use mixtape_fs::change::{Apply, Outcome, RepoChange, rewrite_placements};

use crate::auth::safe_next;
use crate::edit::{forbidden, wants_json};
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

#[derive(Serialize)]
struct ErrorJson<'a> {
    error: &'a str,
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
            return (status, Json(ErrorJson { error: msg })).into_response();
        }
        match self {
            Self::Forbidden => forbidden("Your session ended. Sign in again; nothing changed.\n"),
            _ => (status, format!("{msg}\n")).into_response(),
        }
    }
}

/// Checks the hub can write and the request carries a live session and its CSRF token
/// from this origin. Every handler that changes something calls it first, before reading
/// the store or checking the form, so a signed-out or cross-origin post does no work.
pub(crate) fn authorise(s: &AppState, headers: &HeaderMap, csrf: &str) -> Result<(), ChangeError> {
    match &s.writer {
        None => Err(ChangeError::ReadOnly),
        Some(w) if w.authorised(headers, csrf) => Ok(()),
        Some(_) => Err(ChangeError::Forbidden),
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
    (status, Json(ErrorJson { error: msg })).into_response()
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
    /// The owner's CLI (`mixtaped`) with a CLI token `admin_api` checked. A [`CliAuth`]
    /// comes only from `CliTokens::check`, so this can't be had without the token.
    /// Commits carry `Mixtape-Change: cli`.
    Cli(&'a CliAuth),
    /// An agent on a paired machine, through the built-in MCP server with that machine's
    /// gateway token. Commits carry `Mixtape-Change: mcp`, are never pushed, and background
    /// sync never sends them: they wait for a passkey tap.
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
    /// A save that sends nothing by itself (settings, or a change with Send on save off).
    pub(crate) fn saved(next: String) -> Self {
        Self::of(next, false, false, None)
    }

    fn of(next: String, needs_passkey: bool, sent: bool, update: Option<u64>) -> Self {
        let message = match (sent, needs_passkey) {
            (true, _) => "Synced to your machines".to_owned(),
            (false, true) => "Saved · tap your passkey to send".to_owned(),
            (false, false) => "Saved".to_owned(),
        };
        Self {
            ok: true,
            next,
            send: needs_passkey,
            needs_passkey,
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

/// What a Knowledge save tells the page about sending it: `(needs_passkey, sent, update)`.
/// The page script (`json`) gets background sync's verdict as soon as its checks have one,
/// and the push runs after the answer ([`crate::distribute::worker`]). A plain form post
/// leads to a new page, which should show the update stored, so it waits for the round.
pub(crate) async fn send_after_save(s: &AppState, json: bool) -> (bool, bool, Option<u64>) {
    use crate::distribute::AutoReleaseOutcome;
    use crate::distribute::worker::{AfterSave, after_save};
    if json {
        return match after_save(s).await {
            AfterSave::Sending(n) => (false, true, Some(n)),
            AfterSave::Queued => (false, false, None),
            AfterSave::NeedsPasskey => (true, false, None),
        };
    }
    match crate::distribute::try_auto_release(s).await {
        AutoReleaseOutcome::Released(n) => (false, true, Some(n)),
        AutoReleaseOutcome::UpToDate => match s
            .writer
            .as_ref()
            .and_then(|w| w.releases.numbers().last().copied())
        {
            Some(n) => (false, true, Some(n)),
            None => (true, false, None),
        },
        _ => (true, false, None),
    }
}

/// The answer to a change: JSON [`Done`] for the page script (`send`/`needs_passkey` when
/// it should ask for the passkey tap that sends it, `sent` and `update` when an active
/// timed delegation signed a routine change and is sending it), or a redirect without
/// script.
pub(crate) async fn respond(
    s: &AppState,
    headers: &HeaderMap,
    outcome: &Outcome,
    next: &str,
) -> Response {
    let mut next = with_flash(next, outcome);
    let knowledge =
        matches!(outcome, Outcome::Committed { kinds, .. } if kinds.contains(&RepoKind::Knowledge));
    let want_send = knowledge && s.writer.as_ref().is_some_and(|w| w.settings().send_on_save);
    let (send, auto_sent, update) = if want_send {
        send_after_save(s, wants_json(headers)).await
    } else {
        (false, false, None)
    };
    if auto_sent {
        next = append_sent_param(&next);
    }
    if wants_json(headers) {
        let mut done = Done::of(next, send, auto_sent, update);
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
