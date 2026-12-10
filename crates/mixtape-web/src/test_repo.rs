//! Shared helpers for `mixtape-web`'s unit tests (throwaway git repos, minimal hubs,
//! HTTP/SSE request runners, and passkey-signed releases).

use std::path::Path;
use std::pin::Pin;
use std::process::Command;
use std::sync::Mutex;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::release::{FORMAT, Manifest};
use mixtape_fs::change::{Apply, RepoChange};
use mixtape_verify::VerifiedRelease;
use tower::ServiceExt as _;

use crate::change::{ChangeError, Outcome};
use crate::{Access, AppState, Writer};

pub(crate) const ORIGIN: &str = "https://hub.test";
pub(crate) const LOGIN: &str = "owner@github";

/// Runs git in `dir`, ignoring any git environment of the test runner.
pub(crate) fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .current_dir(dir)
        .args(args)
        .env_remove("GIT_DIR")
        .env_remove("GIT_WORK_TREE")
        .env_remove("GIT_INDEX_FILE")
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).into_owned()
}

pub(crate) fn git_trim(dir: &Path, args: &[&str]) -> String {
    git(dir, args).trim().to_owned()
}

/// Initializes a git repo on `main` in `dir` with `files` committed.
pub(crate) fn init_repo(dir: &Path, files: &[(&str, &str)]) {
    std::fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "--quiet", "--initial-branch=main"]);
    git(dir, &["config", "commit.gpgsign", "false"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.invalid"]);
    for (rel, text) in files {
        let path = dir.join(rel);
        std::fs::create_dir_all(path.parent().unwrap()).unwrap();
        std::fs::write(path, text).unwrap();
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "--quiet", "--allow-empty", "-m", "start"]);
}

/// A repo on `main` with its own identity, holding `AGENTS.md` and `files` in one commit.
pub(crate) fn repo(files: &[(&str, &str)]) -> tempfile::TempDir {
    let dir = tempfile::tempdir().unwrap();
    let mut all = Vec::with_capacity(files.len() + 1);
    all.push(("AGENTS.md", "# Rules\n"));
    all.extend_from_slice(files);
    init_repo(dir.path(), &all);
    dir
}

/// Executes a planned repo change directly (without a router or lock contention).
pub(crate) fn commit_plan(
    plan: Result<(Vec<RepoChange>, Apply), String>,
) -> Result<Outcome, ChangeError> {
    let (repos, apply) = plan.map_err(ChangeError::Refused)?;
    mixtape_fs::change::run(&Mutex::new(()), false, &repos, apply).map_err(ChangeError::Refused)
}

/// Sends a request through `app`, returning `(status, headers, body_utf8)`.
pub(crate) async fn send(
    app: &axum::Router,
    req: Request<Body>,
) -> (StatusCode, HeaderMap, String) {
    let res = app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let bytes = to_bytes(res.into_body(), 1 << 20).await.unwrap();
    (
        status,
        headers,
        String::from_utf8_lossy(&bytes).into_owned(),
    )
}

/// Sends a request through `app`, returning `(status, body_utf8)`.
pub(crate) async fn call(app: &axum::Router, req: Request<Body>) -> (StatusCode, String) {
    let (status, _, body) = send(app, req).await;
    (status, body)
}

/// Minimal hub with an empty `Knowledge` folder and fresh `Writer` (no passkey enrolled).
pub(crate) fn empty_hub(
    peers: &[&str],
    passkey_only: bool,
) -> (tempfile::TempDir, AppState, axum::Router) {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    std::fs::create_dir_all(&knowledge).unwrap();
    let sources = mixtape_fs::Sources {
        home: home.clone(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::ZERO).unwrap();
    let peers = peers.iter().map(|s| (*s).to_owned()).collect();
    let state = AppState::new(sources, "hub", peers, Some(writer));
    let app = if passkey_only {
        crate::router(state.clone(), Access::passkey_only())
    } else {
        crate::test_router(state.clone(), &[LOGIN])
    };
    (tmp, state, app)
}

/// Builds a same-origin form-urlencoded POST as the owner (with optional session cookie token
/// and `Accept: application/json`).
pub(crate) fn form_req(
    path: &str,
    cookie_token: Option<&str>,
    body: &str,
    accept_json: bool,
) -> Request<Body> {
    let mut r = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if let Some(tok) = cookie_token {
        r = r.header(header::COOKIE, format!("{}={tok}", crate::auth::COOKIE));
    }
    if accept_json {
        r = r.header(header::ACCEPT, "application/json");
    }
    r.body(Body::from(body.to_owned())).unwrap()
}

/// Builds a JSON request as the Tailscale owner with an optional Bearer token.
pub(crate) fn bearer_json(
    method: &str,
    path: &str,
    token: Option<&str>,
    body: Option<String>,
) -> Request<Body> {
    let mut r = Request::builder()
        .method(method)
        .uri(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::CONTENT_TYPE, "application/json");
    if let Some(t) = token {
        r = r.header(header::AUTHORIZATION, format!("Bearer {t}"));
    }
    r.body(body.map_or_else(Body::empty, Body::from)).unwrap()
}

/// Issues a single-use passkey confirmation grant for `action` on the session whose raw
/// cookie value is `cookie_token`.
pub(crate) fn grant_for(writer: &Writer, cookie_token: &str, action: &str) -> String {
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{}={cookie_token}", crate::auth::COOKIE)
            .parse()
            .unwrap(),
    );
    writer
        .auth
        .grant(&writer.auth.session_key(&h).unwrap(), action)
}

/// Every file under `dir`, git objects included, whose bytes contain `needle`.
pub(crate) fn files_with(dir: &Path, needle: &str) -> Vec<String> {
    let mut out = Vec::new();
    let mut todo = vec![dir.to_path_buf()];
    while let Some(p) = todo.pop() {
        if p.is_dir() {
            todo.extend(std::fs::read_dir(&p).unwrap().map(|e| e.unwrap().path()));
        } else if std::fs::read(&p)
            .is_ok_and(|b| b.windows(needle.len()).any(|w| w == needle.as_bytes()))
        {
            out.push(p.display().to_string());
        }
    }
    out
}

/// An empty owner-signed verified release numbered `number` for `origin`.
pub(crate) fn empty_release(
    passkey: &mut crate::test_passkey::Authenticator,
    origin: &str,
    number: u64,
) -> VerifiedRelease {
    passkey.verified_release(&Manifest {
        format: FORMAT,
        number,
        created: 0,
        hub: origin.to_owned(),
        sources: Vec::new(),
        owner_keys: Vec::new(),
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    })
}

/// The next chunk of an SSE stream, or `None` when it ended; panics if nothing comes soon.
pub(crate) async fn next_sse(body: &mut Body) -> Option<String> {
    within_sse(Duration::from_secs(5), body).await
}

/// The next chunk of an SSE stream within `wait`.
pub(crate) async fn within_sse(wait: Duration, body: &mut Body) -> Option<String> {
    let frame = tokio::time::timeout(
        wait,
        std::future::poll_fn(|cx| http_body::Body::poll_frame(Pin::new(&mut *body), cx)),
    )
    .await
    .expect("the stream said nothing in time");
    frame.map(|f| String::from_utf8(f.unwrap().into_data().unwrap().to_vec()).unwrap())
}

/// Asserts no SSE frame arrives for 200 ms.
pub(crate) async fn quiet_sse(body: &mut Body) {
    let more = tokio::time::timeout(
        Duration::from_millis(200),
        std::future::poll_fn(|cx| http_body::Body::poll_frame(Pin::new(&mut *body), cx)),
    )
    .await;
    assert!(more.is_err(), "expected nothing, got {more:?}");
}
