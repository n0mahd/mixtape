//! Local Mixtape's gate, through the real router: only this address, with this start's
//! secret, reaches a page, and only this origin may change anything.

use std::sync::Arc;

use axum::body::Body;
use axum::http::{Request, StatusCode};
use mixtape_client::config::Paths;
use mixtape_client::ui::{Gate, app};
use tower::ServiceExt as _;

struct Local {
    home: tempfile::TempDir,
    gate: Arc<Gate>,
    router: axum::Router,
}

fn local() -> Local {
    let home = tempfile::tempdir().unwrap();
    let gate = Arc::new(Gate::new(4321));
    let router = app(Arc::new(Paths::new(home.path())), Arc::clone(&gate));
    Local { home, gate, router }
}

async fn send(l: &Local, req: Request<Body>) -> (StatusCode, axum::http::HeaderMap, String) {
    let res = l.router.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let body = axum::body::to_bytes(res.into_body(), 1 << 20)
        .await
        .unwrap();
    (status, headers, String::from_utf8_lossy(&body).into_owned())
}

fn get(path: &str, host: &str) -> Request<Body> {
    Request::get(path)
        .header("host", host)
        .body(Body::empty())
        .unwrap()
}

const HOST: &str = "127.0.0.1:4321";

#[tokio::test]
async fn the_secret_and_this_host_open_the_page() {
    let l = local();
    let base = l.gate.base();
    let (status, headers, body) = send(&l, get(&base, HOST)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("<h1>This machine</h1>"), "{body}");
    assert!(
        body.contains("paired with a hub yet"),
        "an unpaired login is told so"
    );
    assert!(body.contains(&format!("href=\"{base}static/mixtape.css\"")));
    assert_eq!(headers["referrer-policy"], "no-referrer");
    assert_eq!(headers["cache-control"], "no-store");
    assert!(
        headers["content-security-policy"]
            .to_str()
            .unwrap()
            .contains("frame-ancestors 'none'")
    );
    assert!(headers.get("access-control-allow-origin").is_none());
    assert!(headers.get("set-cookie").is_none());

    let (status, headers, _) = send(&l, get(&format!("{base}static/mixtape.css"), HOST)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        headers["content-type"]
            .to_str()
            .unwrap()
            .starts_with("text/css")
    );
}

#[tokio::test]
async fn anything_else_gets_a_bare_404() {
    let l = local();
    let base = l.gate.base();
    let wrong_secret = format!("/{}/", "0".repeat(base.len() - 2));
    for (path, host) in [
        ("/", HOST),
        ("/static/mixtape.css", HOST),
        ("/alive", HOST),
        (wrong_secret.as_str(), HOST),
        (base.as_str(), "evil.example:4321"),
        (base.as_str(), "localhost:4321"),
        (base.as_str(), "127.0.0.1:9999"),
    ] {
        let (status, _, body) = send(&l, get(path, host)).await;
        assert_eq!(
            (status, body.as_str()),
            (StatusCode::NOT_FOUND, "Not found.\n"),
            "{path} via {host}"
        );
    }
    let (status, _, _) = send(&l, Request::get(&base).body(Body::empty()).unwrap()).await;
    assert_eq!(status, StatusCode::NOT_FOUND, "no Host at all");
}

#[tokio::test]
async fn changes_come_only_from_this_origin() {
    let l = local();
    let base = l.gate.base();
    let post = |origin: Option<&str>, fetch_site: Option<&str>| {
        let mut b = Request::post(&base).header("host", HOST);
        if let Some(o) = origin {
            b = b.header("origin", o);
        }
        if let Some(s) = fetch_site {
            b = b.header("sec-fetch-site", s);
        }
        b.body(Body::empty()).unwrap()
    };
    for (origin, site) in [
        (Some("https://evil.example"), None),
        (Some("http://127.0.0.1:9999"), Some("same-site")),
        (Some("null"), None),
        (None, Some("cross-site")),
        (None, None),
    ] {
        let (status, ..) = send(&l, post(origin, site)).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{origin:?} {site:?}");
    }
    // From the page itself the gate lets it through (to a route that takes no posts yet).
    let (status, ..) = send(&l, post(Some("http://127.0.0.1:4321"), None)).await;
    assert_eq!(status, StatusCode::METHOD_NOT_ALLOWED);
}

fn form(l: &Local, path: &str, body: &str) -> Request<Body> {
    Request::post(format!("{}{path}", l.gate.base()))
        .header("host", HOST)
        .header("origin", "http://127.0.0.1:4321")
        .header("content-type", "application/x-www-form-urlencoded")
        .body(Body::from(body.to_owned()))
        .unwrap()
}

#[tokio::test]
async fn every_change_needs_the_pages_token() {
    let l = local();
    for (path, body) in [
        ("bring", "key=skill%3A~%2F.claude%2Fskills%2Fx"),
        ("off", "kind=skill&name=alpha&on=0"),
        ("proposals/send", ""),
        ("proposals/remove", "key=0123456789abcdef0123456789abcdef"),
    ] {
        let (status, ..) = send(&l, form(&l, path, body)).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{path} without a token");
        let wrong = format!("csrf={}&{body}", "f".repeat(64));
        let (status, ..) = send(&l, form(&l, path, &wrong)).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{path} with another token");
    }
}

#[tokio::test]
async fn a_switch_turns_a_skill_off_here_and_on_again() {
    let l = local();
    let file = l.home.path().join(".config/mixtape/overrides.toml");
    let csrf = l.gate.csrf().to_owned();
    let (status, headers, _) = send(
        &l,
        form(
            &l,
            "off",
            &format!("csrf={csrf}&kind=skill&name=alpha&on=0"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers["location"],
        format!("{}off?done=off", l.gate.base())
    );
    let text = std::fs::read_to_string(&file).unwrap();
    assert!(text.contains("skills_off = [\"alpha\"]"), "{text}");
    let (status, ..) = send(
        &l,
        form(
            &l,
            "off",
            &format!("csrf={csrf}&kind=skill&name=alpha&on=1"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(!file.exists(), "nothing off: no file");
    let (status, ..) = send(
        &l,
        form(
            &l,
            "off",
            &format!("csrf={csrf}&kind=skill&name=..%2Fx&on=0"),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
}
