//! Shared test harness (`Hub`, `Browser`, request/passkey helpers) and test submodules
//! for [`crate::edit`].

mod confirm;
mod editor;
mod local_http;
mod passkeys;

use std::fs;
use std::path::Path;
use std::process::Command;

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode, header};
use mixtape_core::kernel::Slug;
use mixtape_fs::{Project, Sources};
use tower::ServiceExt;

use crate::AppState;
use crate::test_passkey::Authenticator;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";

#[test]
fn minutes_read_as_hours_and_minutes() {
    assert_eq!(super::hours_minutes(716), "11 h 56 min");
    assert_eq!(super::hours_minutes(120), "2 h");
    assert_eq!(super::hours_minutes(1), "1 min");
}

#[test]
fn days_are_civil_dates() {
    assert_eq!(super::day(0), "1970-01-01");
    assert_eq!(super::day(1_795_737_600), "2026-11-27");
}

fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .args(args)
        .current_dir(dir)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).into_owned()
}

fn repo(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "-q", "-b", "main"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.com"]);
    for (rel, text) in files {
        let path = dir.join(rel);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, text).unwrap();
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

struct Hub {
    state: std::path::PathBuf,
    _tmp: tempfile::TempDir,
    knowledge: std::path::PathBuf,
    project: std::path::PathBuf,
    app_state: AppState,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

fn hub() -> Hub {
    hub_with(std::time::Duration::from_mins(30))
}

fn hub_with(first_run: std::time::Duration) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            (
                "memory/fact.md",
                "---\nname: fact\ndescription: A fact\nmetadata:\n  type: user\n---\nOld body.\n",
            ),
            ("memory/other.md", "---\nname: other\n---\nUntouched.\n"),
        ],
    );
    let project = home.join("Projects/shop");
    repo(
        &project,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".agents/skills/stock/SKILL.md",
                "---\ndescription: Count\n---\nBody\n",
            ),
        ],
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: project.clone(),
        }],
    };
    let writer = super::Writer::open(ORIGIN, &home.join("state"), first_run).unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let csrf = writer
        .auth
        .session(&{
            let mut h = axum::http::HeaderMap::new();
            h.insert(
                header::COOKIE,
                format!("{}={cookie}", crate::auth::COOKIE).parse().unwrap(),
            );
            h
        })
        .unwrap()
        .csrf;
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = crate::test_router(state.clone(), &[LOGIN]);
    Hub {
        state: home.join("state"),
        _tmp: tmp,
        knowledge,
        project,
        app_state: state,
        app,
        cookie,
        csrf,
    }
}

async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, String, String) {
    let res = hub.app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let location = res
        .headers()
        .get(header::LOCATION)
        .map_or_else(String::new, |v| v.to_str().unwrap().to_owned());
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    (
        status,
        location,
        String::from_utf8_lossy(&body).into_owned(),
    )
}

fn get(hub: &Hub, path: &str, signed_in: bool) -> Request<Body> {
    let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
    if signed_in {
        req = req.header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie),
        );
    }
    req.body(Body::empty()).unwrap()
}

fn post(
    hub: &Hub,
    path: &str,
    fields: &[(&str, &str)],
    origin: &str,
    signed_in: bool,
) -> Request<Body> {
    let body: String = fields
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, origin)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if signed_in {
        req = req.header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie),
        );
    }
    req.body(Body::from(body)).unwrap()
}

fn urlencode(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

fn base_of(page: &str) -> String {
    let at = page.find(r#"name="base" value=""#).unwrap() + r#"name="base" value=""#.len();
    page[at..at + 32].to_owned()
}

fn json(path: &str, body: &str, origin: &str) -> Request<Body> {
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, origin)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(body.to_owned()))
        .unwrap()
}

/// A browser: its cookie and the page's CSRF token once signed in.
#[derive(Clone, Default)]
struct Browser {
    cookie: String,
    csrf: String,
}

/// Posts JSON as the page's script does; returns status, the new cookie if one was
/// set, and the body.
async fn call_json(
    hub: &Hub,
    path: &str,
    body: &serde_json::Value,
    browser: &Browser,
) -> (StatusCode, Option<String>, String) {
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .header("x-mixtape-csrf", &browser.csrf);
    if !browser.cookie.is_empty() {
        req = req.header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, browser.cookie),
        );
    }
    let res = hub
        .app
        .clone()
        .oneshot(req.body(Body::from(body.to_string())).unwrap())
        .await
        .unwrap();
    let status = res.status();
    let cookie = res
        .headers()
        .get(header::SET_COOKIE)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.strip_prefix("__Host-mixtape="))
        .and_then(|v| v.split(';').next())
        .filter(|v| !v.is_empty())
        .map(str::to_owned);
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    (status, cookie, String::from_utf8_lossy(&body).into_owned())
}

/// A GET as `browser`: status, Location and body.
async fn page_as(hub: &Hub, path: &str, browser: &Browser) -> (StatusCode, String, String) {
    let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
    if !browser.cookie.is_empty() {
        req = req.header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, browser.cookie),
        );
    }
    send(hub, req.body(Body::empty()).unwrap()).await
}

/// A form POST as `browser`.
async fn form_as(
    hub: &Hub,
    path: &str,
    fields: &[(&str, &str)],
    browser: &Browser,
) -> (StatusCode, String, String) {
    let body: String = fields
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    let req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, browser.cookie),
        )
        .body(Body::from(body))
        .unwrap();
    send(hub, req).await
}

/// Fills in the CSRF token from a page, as the browser would have it.
async fn with_csrf(hub: &Hub, cookie: String) -> Browser {
    let mut b = Browser {
        cookie,
        csrf: String::new(),
    };
    let (status, _, page) = page_as(hub, "/settings", &b).await;
    assert_eq!(status, StatusCode::OK, "signed in");
    let marker = r#"<meta name="mixtape-csrf" content=""#;
    let at = page.find(marker).unwrap() + marker.len();
    // Masked for each answer (`auth::mask_csrf`), so read to the closing quote.
    let end = at + page[at..].find('"').unwrap();
    b.csrf = page[at..end].to_owned();
    b
}

fn options(body: &str) -> (String, serde_json::Value) {
    let v: serde_json::Value = serde_json::from_str(body).unwrap();
    (v["flow"].as_str().unwrap().to_owned(), v["options"].clone())
}

/// Starts an enrolment; answers the flow and options.
async fn enrol_start(
    hub: &Hub,
    browser: &Browser,
    body: serde_json::Value,
) -> (String, serde_json::Value) {
    let (status, _, body) = call_json(hub, "/auth/enrol/start", &body, browser).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    options(&body)
}

async fn enrol_finish(
    hub: &Hub,
    browser: &Browser,
    flow: &str,
    options: &serde_json::Value,
    key: &mut Authenticator,
) -> (StatusCode, Option<String>, String) {
    let credential = key.register(options);
    call_json(
        hub,
        "/auth/enrol/finish",
        &serde_json::json!({ "flow": flow, "credential": credential }),
        browser,
    )
    .await
}

/// Enrols the first passkey in the first-run window; the browser is then signed in.
async fn first_passkey(hub: &Hub, key: &mut Authenticator) -> Browser {
    let anon = Browser::default();
    let (flow, opts) = enrol_start(hub, &anon, serde_json::json!({ "name": "Laptop" })).await;
    let (status, cookie, body) = enrol_finish(hub, &anon, &flow, &opts, key).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    with_csrf(hub, cookie.unwrap()).await
}

async fn sign_in_with(hub: &Hub, key: &mut Authenticator) -> Browser {
    let anon = Browser::default();
    let (status, _, body) = call_json(
        hub,
        "/auth/signin/start",
        &serde_json::json!({ "next": "/settings" }),
        &anon,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let (flow, opts) = options(&body);
    let credential = key.assert(&opts);
    let (status, cookie, body) = call_json(
        hub,
        "/auth/signin/finish",
        &serde_json::json!({ "flow": flow, "credential": credential }),
        &anon,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    Browser {
        cookie: cookie.unwrap(),
        csrf: String::new(),
    }
}

/// One confirmation for `action`; uses a fresh tap or reuses the session's 24h window.
async fn confirm(
    hub: &Hub,
    browser: &Browser,
    key: &mut Authenticator,
    action: &str,
) -> Result<String, StatusCode> {
    let (status, _, body) = call_json(
        hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": action }),
        browser,
    )
    .await;
    if status != StatusCode::OK {
        return Err(status);
    }
    if let Some(grant) = serde_json::from_str::<serde_json::Value>(&body)
        .ok()
        .and_then(|v| {
            v.get("grant")
                .and_then(serde_json::Value::as_str)
                .map(ToOwned::to_owned)
        })
    {
        return Ok(grant);
    }
    let (flow, opts) = options(&body);
    let credential = key.assert(&opts);
    let (status, _, body) = call_json(
        hub,
        "/auth/confirm/finish",
        &serde_json::json!({ "flow": flow, "credential": credential }),
        browser,
    )
    .await;
    if status != StatusCode::OK {
        return Err(status);
    }
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    Ok(v["grant"].as_str().unwrap().to_owned())
}

/// Adds a second passkey from a signed-in browser, with a tap from `existing`.
async fn add_passkey(
    hub: &Hub,
    browser: &Browser,
    existing: &mut Authenticator,
    new: &mut Authenticator,
    name: &str,
) {
    let grant = confirm(hub, browser, existing, "enrol").await.unwrap();
    let (flow, opts) = enrol_start(
        hub,
        browser,
        serde_json::json!({ "name": name, "grant": grant }),
    )
    .await;
    let (status, _, body) = enrol_finish(hub, browser, &flow, &opts, new).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

/// How many passkeys the hub holds, from its store on disk.
fn writer_keys(hub: &Hub) -> usize {
    let text = fs::read_to_string(hub.state.join("passkeys.json")).unwrap_or_default();
    serde_json::from_str::<serde_json::Value>(&text)
        .ok()
        .and_then(|v| v["keys"].as_array().map(Vec::len))
        .unwrap_or(0)
}

fn stored_sessions(hub: &Hub) -> usize {
    let text = fs::read_to_string(hub.state.join("sessions.json")).unwrap();
    let value: serde_json::Value = serde_json::from_str(&text).unwrap();
    value
        .get("sessions")
        .and_then(serde_json::Value::as_object)
        .or_else(|| value.as_object())
        .unwrap()
        .len()
}

/// A key pasted into an editor is refused before anything is written or committed,
/// naming the line, never repeating it, and keeping the owner's text in the editor.
#[tokio::test]
async fn a_secret_in_an_editor_save_is_refused_and_nothing_is_committed() {
    let hub = hub();
    // Built here, so no key-shaped literal sits in the source.
    let key = format!("{}{}", "ghp_", "Q7xK2mP9vR4tY8wZ3nB6cF1hJ5aD0sL9");
    let before = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    for (path, text) in [
        (
            "/memory/fact/edit",
            format!("---\nname: fact\ndescription: A fact\n---\nToken {key} here.\n"),
        ),
        (
            "/instructions/global/AGENTS.md/edit",
            format!("# Rules\nexport GH_TOKEN={key}\n"),
        ),
    ] {
        let (_, _, page) = send(&hub, get(&hub, path, true)).await;
        let base = base_of(&page);
        let (status, _, page) = send(
            &hub,
            post(
                &hub,
                path,
                &[("csrf", &hub.csrf), ("base", &base), ("text", &text)],
                ORIGIN,
                true,
            ),
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{path}: the editor again");
        assert!(
            page.contains("looks like a key, token or password"),
            "{page}"
        );
        assert!(page.contains("Line "), "{page}");
        // The text stays in the editor (escaped), so it can be fixed and saved.
        assert!(
            page.contains("here.") || page.contains("GH_TOKEN"),
            "{page}"
        );

        let mut req = post(
            &hub,
            path,
            &[("csrf", &hub.csrf), ("base", &base), ("text", &text)],
            ORIGIN,
            true,
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let (_, _, body) = send(&hub, req).await;
        let v: serde_json::Value = serde_json::from_str(&body).expect("JSON");
        let error = v["error"].as_str().unwrap();
        assert!(error.contains("secrets never go in git"), "{body}");
        assert!(!error.contains(&key), "never repeated: {body}");
    }
    assert_eq!(git(&hub.knowledge, &["rev-parse", "HEAD"]), before);
    assert!(
        !fs::read_to_string(hub.knowledge.join("memory/fact.md"))
            .unwrap()
            .contains(&key)
    );
}
