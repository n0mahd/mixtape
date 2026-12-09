//! Artifacts end to end through the real routers (decision 0111): the switch, publishing,
//! the sandboxed preview's headers, the hub's own CSP left alone, the public listener's
//! isolation (no hub routes, no cookies), public domains, share links with passwords,
//! grants, expiry, revocation and the rate limit, Caddy's `ask`, zip export and upload, and
//! the secret scan.

use std::fs;
use std::sync::Arc;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::artifacts::port::ArtifactStore;
use mixtape_core::artifacts::{
    Domain, DomainName, DomainStatus, DomainTarget, Publisher, ShareLink, SiteSlug,
};
use mixtape_fs::Sources;
use mixtape_fs::artifacts::FsArtifactStore;
use mixtape_web::{AppState, ArtifactConfig, Writer, public_router};
use sha2::{Digest, Sha256};
use tower::ServiceExt;

use crate::common::{git, urlencode};
use crate::serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const HUB_CSP: &str = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";
const PREVIEW_CSP: &str =
    "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'self'";

struct Hub {
    _tmp: tempfile::TempDir,
    app: axum::Router,
    public: axum::Router,
    store: Arc<FsArtifactStore>,
    cookie: String,
    csrf: String,
}

fn hub_with(listener: bool) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(&knowledge, &["config", "user.email", "test@example.com"]);
    fs::write(knowledge.join("AGENTS.md"), "# Rules\n").unwrap();
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);
    let sources = Sources {
        home: home.clone(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let store =
        Arc::new(FsArtifactStore::open(&home.join("state/artifacts"), 50 << 20, [7; 32]).unwrap());
    let config = ArtifactConfig {
        public_url: Some("https://share.test".into()),
        bind: listener.then(|| "127.0.0.1:8787".into()),
        dns_resolver: None,
    };
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer))
        .with_artifacts(store.clone(), config);
    Hub {
        _tmp: tmp,
        app: serve::hub(state.clone(), LOGIN),
        public: public_router(state),
        store,
        cookie,
        csrf,
    }
}

fn hub() -> Hub {
    hub_with(true)
}

struct Res {
    status: StatusCode,
    headers: HeaderMap,
    body: Vec<u8>,
}

impl Res {
    fn text(&self) -> String {
        String::from_utf8_lossy(&self.body).into_owned()
    }
    fn header(&self, name: &str) -> String {
        self.headers
            .get(name)
            .map_or_else(String::new, |v| v.to_str().unwrap().to_owned())
    }
}

async fn send(app: &axum::Router, req: Request<Body>) -> Res {
    let res = app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let body = to_bytes(res.into_body(), 1 << 26).await.unwrap().to_vec();
    Res {
        status,
        headers,
        body,
    }
}

fn get(hub: &Hub, path: &str) -> Request<Body> {
    Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, &hub.cookie)
        .body(Body::empty())
        .unwrap()
}

fn form(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> Request<Body> {
    let mut all = vec![("csrf", hub.csrf.as_str())];
    all.extend_from_slice(fields);
    let body: String = all
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(body))
        .unwrap()
}

fn owner_call(hub: &Hub, method: &str, path: &str, kind: &str, body: Vec<u8>) -> Request<Body> {
    Request::builder()
        .method(method)
        .uri(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header("x-mixtape-csrf", &hub.csrf)
        .header(header::CONTENT_TYPE, kind)
        .header(header::ACCEPT, "application/json")
        .body(Body::from(body))
        .unwrap()
}

fn public_get(host: &str, path: &str) -> Request<Body> {
    Request::get(path)
        .header(header::HOST, host)
        .body(Body::empty())
        .unwrap()
}

fn hex(b: &[u8]) -> String {
    b.iter().fold(String::new(), |mut out, x| {
        use std::fmt::Write as _;
        let _ = write!(out, "{x:02x}");
        out
    })
}

async fn turn_on(hub: &Hub) {
    let r = send(
        &hub.app,
        form(hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
}

/// Publishes through the three upload endpoints, as the page script does.
async fn publish(hub: &Hub, slug: &str, files: &[(&str, &[u8])]) -> Res {
    publish_with(hub, slug, files, None).await
}

/// [`publish`], with the site's config file's text.
async fn publish_with(hub: &Hub, slug: &str, files: &[(&str, &[u8])], config: Option<&str>) -> Res {
    let wire: Vec<_> = files
        .iter()
        .map(|(p, b)| {
            serde_json::json!({ "path": p, "sha256": hex(&Sha256::digest(b)), "size": b.len() })
        })
        .collect();
    let start = serde_json::json!({ "slug": slug, "title": slug, "files": wire, "config": config });
    let r = send(
        &hub.app,
        owner_call(
            hub,
            "POST",
            "/artifacts/upload/start",
            "application/json",
            serde_json::to_vec(&start).unwrap(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let started: serde_json::Value = serde_json::from_slice(&r.body).unwrap();
    for (_, b) in files {
        let sha = hex(&Sha256::digest(b));
        if started["missing"]
            .as_array()
            .unwrap()
            .iter()
            .any(|m| m == &serde_json::Value::String(sha.clone()))
        {
            let r = send(
                &hub.app,
                owner_call(
                    hub,
                    "PUT",
                    &format!("/artifacts/upload/blob/{sha}"),
                    "application/octet-stream",
                    b.to_vec(),
                ),
            )
            .await;
            assert_eq!(r.status, StatusCode::OK, "{}", r.text());
        }
    }
    let finish = serde_json::json!({ "draft": started["draft"] });
    send(
        &hub.app,
        owner_call(
            hub,
            "POST",
            "/artifacts/upload/finish",
            "application/json",
            serde_json::to_vec(&finish).unwrap(),
        ),
    )
    .await
}

async fn published(hub: &Hub, slug: &str, files: &[(&str, &[u8])]) {
    let r = publish(hub, slug, files).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
}

const SITE: &[(&str, &[u8])] = &[
    (
        "index.html",
        b"<!doctype html><h1>Hello</h1><script src=app.js></script>",
    ),
    ("app.js", b"console.log('hi')"),
    ("notes.md", b"# Notes\n\nSome *words*.\n"),
];

fn activate(hub: &Hub, name: &str, target: DomainTarget) -> String {
    let d = Domain {
        name: DomainName::parse(name).unwrap(),
        challenge: format!("c{:x}", name.len()),
        status: DomainStatus::Active,
        target,
        checked_at: None,
    };
    let challenge = d.challenge.clone();
    hub.store.upsert_domain(&Publisher::Owner, d).unwrap();
    challenge
}

// ---------------------------------------------------------------- the switch

#[tokio::test]
async fn off_everything_answers_404_and_nothing_is_lost() {
    let hub = hub();
    let off = send(&hub.app, get(&hub, "/artifacts")).await;
    assert_eq!(off.status, StatusCode::OK);
    assert!(
        off.text().contains("Artifacts are off") && off.text().contains("/settings#artifacts"),
        "{}",
        off.text()
    );
    for path in ["/artifacts/domains", "/a/site/", "/artifacts/site"] {
        assert_eq!(
            send(&hub.app, get(&hub, path)).await.status,
            StatusCode::NOT_FOUND,
            "{path}"
        );
    }
    let r = send(
        &hub.app,
        owner_call(
            &hub,
            "POST",
            "/artifacts/upload/start",
            "application/json",
            b"{}".to_vec(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::NOT_FOUND);
    let home = send(&hub.app, get(&hub, "/")).await.text();
    assert!(
        !home.contains("href=\"/artifacts\""),
        "no nav item while off"
    );

    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    activate(&hub, "docs.test", DomainTarget::AllPublic);
    let home = send(&hub.app, get(&hub, "/")).await.text();
    assert!(home.contains("href=\"/artifacts\""), "nav item while on");
    assert!(home.contains("All public"), "Home tile: {home}");
    assert_eq!(
        send(&hub.public, public_get("docs.test", "/site/"))
            .await
            .status,
        StatusCode::OK
    );

    let r = send(
        &hub.app,
        form(&hub, "/settings/artifacts", &[("mode", "off")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    let off_again = send(&hub.app, get(&hub, "/artifacts")).await;
    assert_eq!(off_again.status, StatusCode::OK);
    let off_html = off_again.text();
    assert!(
        off_html.contains("Artifacts are off") && !off_html.contains("/artifacts/site"),
        "{off_html}"
    );
    assert_eq!(
        send(&hub.app, get(&hub, "/a/site/")).await.status,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        send(&hub.public, public_get("docs.test", "/site/"))
            .await
            .status,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        send(
            &hub.public,
            public_get(
                "share.test",
                "/.well-known/mixtape-artifacts/ask?domain=docs.test"
            )
        )
        .await
        .status,
        StatusCode::NOT_FOUND
    );
    // Back on, the artifact is still there.
    turn_on(&hub).await;
    assert_eq!(
        send(&hub.app, get(&hub, "/a/site/")).await.status,
        StatusCode::OK
    );
}

// ---------------------------------------------------------------- the preview

#[tokio::test]
async fn the_preview_is_sandboxed_cached_and_gated() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;

    let r = send(&hub.app, get(&hub, "/a/site/")).await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.text().contains("<h1>Hello</h1>"));
    assert_eq!(r.header("content-security-policy"), PREVIEW_CSP);
    assert!(
        !r.header("content-security-policy")
            .contains("allow-same-origin")
    );
    assert_eq!(r.header("x-content-type-options"), "nosniff");
    assert_eq!(
        r.header("referrer-policy"),
        "strict-origin-when-cross-origin"
    );
    assert_eq!(r.header("x-robots-tag"), "noindex, nofollow");
    assert_eq!(r.header("x-frame-options"), "SAMEORIGIN");
    assert_eq!(r.header("set-cookie"), "");
    assert_eq!(
        r.header("cache-control"),
        "private, no-store",
        "never kept: a rollback or a revoke stops it at once"
    );
    let etag = r.header("etag");
    assert_eq!(etag, format!("\"{}\"", hex(&Sha256::digest(SITE[0].1))));

    let again = Request::get("/a/site/")
        .header("tailscale-user-login", LOGIN)
        .header(header::IF_NONE_MATCH, &etag)
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&hub.app, again).await.status, StatusCode::NOT_MODIFIED);

    let v1 = send(&hub.app, get(&hub, "/a/site--v1/app.js")).await;
    assert_eq!(v1.status, StatusCode::OK);
    assert_eq!(v1.header("cache-control"), "private, no-store");
    assert!(v1.header("content-type").starts_with("text/javascript"));

    let slashless = send(&hub.app, get(&hub, "/a/site")).await;
    assert_eq!(slashless.status, StatusCode::PERMANENT_REDIRECT);
    assert_eq!(slashless.header("location"), "/a/site/");

    let md = send(&hub.app, get(&hub, "/a/site/notes.md")).await;
    assert!(md.header("content-type").starts_with("text/html"));
    assert!(md.text().contains("<h1>Notes</h1>"), "{}", md.text());
    assert_eq!(md.header("content-security-policy"), PREVIEW_CSP);
    let raw = send(&hub.app, get(&hub, "/a/site/notes.md?raw")).await;
    assert!(raw.text().starts_with("# Notes"));

    // Another site may not fetch or frame it.
    let cross = Request::get("/a/site/")
        .header("tailscale-user-login", LOGIN)
        .header("sec-fetch-site", "cross-site")
        .body(Body::empty())
        .unwrap();
    assert_eq!(send(&hub.app, cross).await.status, StatusCode::FORBIDDEN);
    let missing = send(&hub.app, get(&hub, "/a/nope/")).await;
    assert_eq!(missing.status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn the_hubs_own_csp_is_unchanged_but_the_artifact_page_may_frame_itself() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    for path in [
        "/",
        "/artifacts",
        "/settings",
        "/artifacts/domains",
        "/skills",
        "/memory",
    ] {
        let r = send(&hub.app, get(&hub, path)).await;
        assert_eq!(r.status, StatusCode::OK, "{path}");
        assert_eq!(r.header("content-security-policy"), HUB_CSP, "{path}");
        assert_eq!(r.header("x-frame-options"), "DENY", "{path}");
    }
    let page = send(&hub.app, get(&hub, "/artifacts/site")).await;
    assert_eq!(page.status, StatusCode::OK);
    let csp = page.header("content-security-policy");
    assert_eq!(
        csp,
        HUB_CSP.replace(
            "frame-ancestors 'none'",
            "frame-src 'self'; frame-ancestors 'none'"
        )
    );
    assert_eq!(page.header("x-frame-options"), "DENY");
    let html = page.text();
    assert!(
        html.contains("sandbox=\"allow-scripts allow-forms allow-downloads\""),
        "{html}"
    );
    assert!(!html.contains("allow-same-origin"));
    assert!(html.contains("artifacts.js"));
    for tab in ["versions", "files", "comments", "sharing"] {
        let r = send(&hub.app, get(&hub, &format!("/artifacts/site?tab={tab}"))).await;
        assert_eq!(r.status, StatusCode::OK, "{tab}");
    }
}

/// A preview request as a browser sends it.
fn browser_get(
    hub: &Hub,
    path: &str,
    site: &'static str,
    dest: &'static str,
    origin: Option<&'static str>,
) -> Request<Body> {
    let mut r = get(hub, path);
    let h = r.headers_mut();
    h.insert(header::HOST, "hub.test".parse().unwrap());
    h.insert("sec-fetch-site", site.parse().unwrap());
    h.insert("sec-fetch-dest", dest.parse().unwrap());
    if let Some(o) = origin {
        h.insert(header::ORIGIN, o.parse().unwrap());
    }
    r
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // one walk through the gate, request by request
async fn a_previews_own_files_load_under_its_grant_and_nothing_else_reaches_them() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    published(&hub, "other", &[("index.html", b"other")]).await;

    // The artifact's page frames the granted address, and Open goes there too.
    let page = send(&hub.app, get(&hub, "/artifacts/site")).await.text();
    let at = page.find("src=\"/a/~").expect("the frame is granted") + "src=\"/a/~".len();
    let grant = page[at..].split('/').next().unwrap().to_owned();
    assert_eq!(grant.len(), 54, "{grant}");
    assert!(page.contains(&format!("href=\"/a/~{grant}/site/\"")));

    // A hub page's <script src="/a/site/app.js">: refused, with or without a grant
    // for another site.
    let r = send(
        &hub.app,
        browser_get(&hub, "/a/site/app.js", "same-origin", "script", None),
    )
    .await;
    assert_eq!(r.status, StatusCode::FORBIDDEN);
    assert!(!r.text().contains("console.log"));
    for dest in ["style", "image", "empty"] {
        let r = send(
            &hub.app,
            browser_get(&hub, "/a/site/app.js", "same-origin", dest, None),
        )
        .await;
        assert_eq!(r.status, StatusCode::FORBIDDEN, "{dest}");
    }
    let foreign = send(
        &hub.app,
        browser_get(
            &hub,
            &format!("/a/~{grant}/other/"),
            "cross-site",
            "iframe",
            None,
        ),
    )
    .await;
    assert_eq!(
        foreign.status,
        StatusCode::FORBIDDEN,
        "a grant names one site"
    );

    // A navigation from the hub (or the address bar) is sent on to a granted address.
    for site in ["same-origin", "none"] {
        let r = send(
            &hub.app,
            browser_get(&hub, "/a/site/notes.md?raw", site, "document", None),
        )
        .await;
        assert_eq!(r.status, StatusCode::FOUND, "{site}");
        let to = r.header("location");
        assert!(
            to.starts_with("/a/~") && to.ends_with("/site/notes.md?raw"),
            "{to}"
        );
        assert_eq!(r.header("cache-control"), "private, no-store");
    }

    // The sandbox's own requests come cross-site from `null`: served under the grant,
    // open to that origin, never with credentials.
    let r = send(
        &hub.app,
        browser_get(
            &hub,
            &format!("/a/~{grant}/site/app.js"),
            "cross-site",
            "script",
            None,
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.text(), "console.log('hi')");
    assert_eq!(r.header("cross-origin-resource-policy"), "cross-origin");
    assert_eq!(r.header("content-security-policy"), PREVIEW_CSP);
    let r = send(
        &hub.app,
        browser_get(
            &hub,
            &format!("/a/~{grant}/site/notes.md?raw"),
            "cross-site",
            "empty",
            Some("null"),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.header("access-control-allow-origin"), "null");
    assert_eq!(r.header("access-control-allow-credentials"), "");
    assert_eq!(r.header("cross-origin-resource-policy"), "cross-origin");
    // A real web origin is refused even with the grant.
    let r = send(
        &hub.app,
        browser_get(
            &hub,
            &format!("/a/~{grant}/site/app.js"),
            "cross-site",
            "empty",
            Some("https://evil.example"),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::FORBIDDEN);
    assert_eq!(r.header("access-control-allow-origin"), "");
    // A grant that was tampered with is no grant.
    let last = if grant.ends_with('A') { 'B' } else { 'A' };
    let bad = format!("{}{last}", &grant[..53]);
    let r = send(
        &hub.app,
        browser_get(
            &hub,
            &format!("/a/~{bad}/site/app.js"),
            "cross-site",
            "script",
            None,
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn hub_and_share_answers_never_redirect_away_or_get_cached() {
    let hub = hub();
    turn_on(&hub).await;
    let config = r#"{"redirects":[{"from":"/away","to":"https://elsewhere.example/"},{"from":"/old","to":"/app.js"}],"headers":[{"source":"/app.js","headers":{"Cache-Control":"public, max-age=31536000"}}]}"#;
    let r = publish_with(&hub, "site", SITE, Some(config)).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let away = send(&hub.app, get(&hub, "/a/site/away")).await;
    assert_eq!(away.status, StatusCode::NOT_FOUND);
    assert_eq!(away.header("location"), "");
    let old = send(&hub.app, get(&hub, "/a/site/old")).await;
    assert_eq!(
        old.header("location"),
        "/a/site/app.js",
        "inside the site is fine"
    );
    let r = send(&hub.app, get(&hub, "/a/site/app.js")).await;
    assert_eq!(r.header("cache-control"), "private, no-store");

    let token = make_link(&hub, "site", &[("label", "x")]).await;
    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/away")),
    )
    .await;
    assert_eq!(r.status, StatusCode::NOT_FOUND);
    assert_eq!(r.header("location"), "");
    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/app.js")),
    )
    .await;
    assert_eq!(r.header("cache-control"), "private, no-store");

    // On its own domain a public site keeps its own redirects and caching.
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    activate(&hub, "docs.test", DomainTarget::AllPublic);
    let r = send(&hub.public, public_get("docs.test", "/site/away")).await;
    assert_eq!(r.header("location"), "https://elsewhere.example/");
    let r = send(&hub.public, public_get("docs.test", "/site/app.js")).await;
    assert_eq!(r.header("cache-control"), "public, max-age=31536000");
}

// ---------------------------------------------------------------- the public listener

#[tokio::test]
async fn the_public_listener_serves_no_hub_route_and_no_cookie() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    activate(&hub, "docs.test", DomainTarget::AllPublic);
    activate(&hub, "*.sites.test", DomainTarget::AllPublic);
    for host in [
        "share.test",
        "docs.test",
        "site.sites.test",
        "hub.test",
        "other.test",
        "",
    ] {
        for path in [
            "/",
            "/api/pending",
            "/api/events",
            "/gateway/x",
            "/settings",
            "/auth/signin/start",
            "/static/mixtape.css",
            "/sw.js",
            "/artifacts",
            "/a/site/",
            "/memory",
        ] {
            // On the wildcard, `/` is the site itself; everything else must miss.
            if host == "site.sites.test" && path == "/" {
                continue;
            }
            let req = Request::get(path)
                .header(header::HOST, host)
                .header(header::COOKIE, &hub.cookie)
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap();
            let r = send(&hub.public, req).await;
            assert_eq!(
                r.status,
                StatusCode::NOT_FOUND,
                "{host}{path}: {}",
                r.text()
            );
            assert_eq!(r.header("set-cookie"), "");
        }
        let post = Request::post("/auth/signin/start")
            .header(header::HOST, host)
            .body(Body::empty())
            .unwrap();
        assert_eq!(send(&hub.public, post).await.status, StatusCode::NOT_FOUND);
    }
}

#[tokio::test]
async fn public_artifacts_serve_on_their_domains_and_shared_ones_never_do() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    published(&hub, "secret", &[("index.html", b"private words")]).await;
    let challenge = activate(
        &hub,
        "docs.test",
        DomainTarget::Artifact(SiteSlug::new("site").unwrap()),
    );
    activate(&hub, "*.sites.test", DomainTarget::AllPublic);
    activate(&hub, "all.test", DomainTarget::AllPublic);

    // Private: nothing anywhere.
    for (host, path) in [
        ("docs.test", "/"),
        ("site.sites.test", "/"),
        ("all.test", "/site/"),
    ] {
        assert_eq!(
            send(&hub.public, public_get(host, path)).await.status,
            StatusCode::NOT_FOUND
        );
    }
    let r = send(
        &hub.app,
        form(
            &hub,
            "/artifacts/site/visibility",
            &[("visibility", "public")],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());

    let r = send(&hub.public, public_get("docs.test", "/")).await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.text().contains("Hello"));
    assert_eq!(r.header("x-content-type-options"), "nosniff");
    assert_eq!(r.header("set-cookie"), "");
    let r = send(&hub.public, public_get("site.sites.test", "/app.js")).await;
    assert_eq!(r.status, StatusCode::OK);
    let r = send(&hub.public, public_get("site--v1.sites.test", "/")).await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.header("cache-control").contains("public"));
    assert!(r.header("cache-control").contains("immutable"));
    let r = send(&hub.public, public_get("all.test", "/site")).await;
    assert_eq!(r.status, StatusCode::PERMANENT_REDIRECT);
    let r = send(&hub.public, public_get("all.test", "/site/")).await;
    assert_eq!(r.status, StatusCode::OK);

    // A shared (not public) artifact is never served by name.
    let r = send(
        &hub.app,
        form(&hub, "/artifacts/secret/shares", &[("label", "x")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    for (host, path) in [("secret.sites.test", "/"), ("all.test", "/secret/")] {
        assert_eq!(
            send(&hub.public, public_get(host, path)).await.status,
            StatusCode::NOT_FOUND,
            "{host}"
        );
    }

    // The domain check's file, only on its own host.
    let r = send(
        &hub.public,
        public_get(
            "docs.test",
            &format!("/.well-known/mixtape-artifacts/{challenge}"),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.text(), challenge);
    let r = send(
        &hub.public,
        public_get(
            "other.test",
            &format!("/.well-known/mixtape-artifacts/{challenge}"),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::NOT_FOUND);
}

/// Publishes one file to `slug` as an agent on a paired machine, through the store.
fn agent_publishes(hub: &Hub, slug: &str, body: &[u8]) -> mixtape_core::artifacts::Target {
    use mixtape_core::artifacts::wire::{PublishFinish, PublishStart, WireFile};
    let agent = Publisher::Agent {
        machine: "box".into(),
    };
    let mut r = body;
    let id = hub.store.put_blob(&agent, None, 1 << 20, &mut r).unwrap();
    let started = hub
        .store
        .start(
            &agent,
            PublishStart {
                slug: slug.into(),
                title: None,
                description: None,
                files: vec![WireFile {
                    path: "index.html".into(),
                    sha256: id,
                    size: body.len() as u64,
                }],
                config: None,
                message: None,
                target: mixtape_core::artifacts::Target::Live,
            },
        )
        .unwrap();
    hub.store
        .finish(
            &agent,
            PublishFinish {
                draft: started.draft,
            },
        )
        .unwrap()
        .target
}

#[tokio::test]
async fn a_numbered_public_address_serves_only_versions_the_owner_made_live() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", &[("index.html", b"v1 reviewed")]).await;
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    activate(&hub, "*.sites.test", DomainTarget::AllPublic);
    let ask = |d: &str| {
        public_get(
            "127.0.0.1:8787",
            &format!("/.well-known/mixtape-artifacts/ask?domain={d}"),
        )
    };
    let v2 = || public_get("site--v2.sites.test", "/");

    // An agent's v2 waits in preview: not at its number, and no certificate for it.
    assert_eq!(
        agent_publishes(&hub, "site", b"v2 unreviewed"),
        mixtape_core::artifacts::Target::Preview
    );
    let r = send(&hub.public, v2()).await;
    assert_eq!(r.status, StatusCode::NOT_FOUND);
    assert!(!r.text().contains("unreviewed"));
    assert_eq!(
        send(&hub.public, ask("site--v2.sites.test")).await.status,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        send(&hub.public, public_get("site.sites.test", "/"))
            .await
            .text(),
        "v1 reviewed"
    );

    // Promoted by the owner: served.
    let r = send(
        &hub.app,
        form(&hub, "/artifacts/site/promote", &[("version", "2")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
    let r = send(&hub.public, v2()).await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.text(), "v2 unreviewed");
    assert_eq!(
        send(&hub.public, ask("site--v2.sites.test")).await.status,
        StatusCode::OK
    );

    // Rolled back to v1: v2 stops at once, at its number too.
    let r = send(
        &hub.app,
        form(&hub, "/artifacts/site/promote", &[("version", "1")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
    assert_eq!(send(&hub.public, v2()).await.status, StatusCode::NOT_FOUND);
    assert_eq!(
        send(&hub.public, ask("site--v2.sites.test")).await.status,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        send(&hub.public, public_get("site--v1.sites.test", "/"))
            .await
            .status,
        StatusCode::OK
    );
}

#[tokio::test]
async fn caddy_asks_before_it_gets_a_certificate() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    published(&hub, "secret", &[("index.html", b"x")]).await;
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    activate(&hub, "docs.test", DomainTarget::AllPublic);
    activate(&hub, "*.sites.test", DomainTarget::AllPublic);
    let pending = Domain {
        name: DomainName::parse("pending.test").unwrap(),
        challenge: "p".into(),
        status: DomainStatus::PendingDns,
        target: DomainTarget::AllPublic,
        checked_at: None,
    };
    hub.store.upsert_domain(&Publisher::Owner, pending).unwrap();
    let ask = |d: &str| {
        public_get(
            "127.0.0.1:8787",
            &format!("/.well-known/mixtape-artifacts/ask?domain={d}"),
        )
    };
    for (d, want) in [
        ("docs.test", StatusCode::OK),
        ("share.test", StatusCode::OK),
        ("site.sites.test", StatusCode::OK),
        ("site--v1.sites.test", StatusCode::OK),
        ("secret.sites.test", StatusCode::NOT_FOUND),
        ("nope.sites.test", StatusCode::NOT_FOUND),
        ("pending.test", StatusCode::NOT_FOUND),
        ("evil.test", StatusCode::NOT_FOUND),
        ("", StatusCode::NOT_FOUND),
    ] {
        assert_eq!(send(&hub.public, ask(d)).await.status, want, "{d}");
    }
}

// ---------------------------------------------------------------- share links

fn token_in(page: &str) -> String {
    let at = page
        .find("https://share.test/s/")
        .expect("the link is shown")
        + "https://share.test/s/".len();
    page[at..at + 43].to_owned()
}

async fn make_link(hub: &Hub, slug: &str, fields: &[(&str, &str)]) -> String {
    let req = {
        let mut r = form(hub, &format!("/artifacts/{slug}/shares"), fields);
        r.headers_mut()
            .insert(header::ACCEPT_ENCODING, "gzip".parse().unwrap());
        r.headers_mut()
            .insert("sec-fetch-site", "same-origin".parse().unwrap());
        r
    };
    let r = send(&hub.app, req).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert!(
        r.header("content-encoding").is_empty(),
        "a page with a secret is never compressed"
    );
    token_in(&r.text())
}

#[tokio::test]
async fn share_links_work_until_revoked_and_expire() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "secret", &[("index.html", b"<p>shared words</p>")]).await;
    let token = make_link(&hub, "secret", &[("label", "review"), ("expires", "never")]).await;

    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/")),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.text().contains("shared words"));
    let csp = r.header("content-security-policy");
    assert!(csp.starts_with("sandbox allow-scripts"), "{csp}");
    assert!(!csp.contains("allow-same-origin"));
    assert!(csp.contains("frame-ancestors 'none'"));
    assert_eq!(r.header("x-frame-options"), "DENY");
    assert_eq!(r.header("referrer-policy"), "no-referrer");
    assert_eq!(r.header("x-robots-tag"), "noindex, nofollow");
    assert_eq!(r.header("set-cookie"), "");
    // The page's own files load into its opaque origin: no `same-origin` policy, and
    // `null` may read them.
    assert_eq!(r.header("cross-origin-resource-policy"), "cross-origin");
    let mut sub = public_get("share.test", &format!("/s/{token}/"));
    sub.headers_mut()
        .insert(header::ORIGIN, "null".parse().unwrap());
    sub.headers_mut()
        .insert("sec-fetch-site", "cross-site".parse().unwrap());
    let r = send(&hub.public, sub).await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.header("cross-origin-resource-policy"), "cross-origin");
    assert_eq!(r.header("access-control-allow-origin"), "null");
    assert_eq!(r.header("access-control-allow-credentials"), "");
    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}")),
    )
    .await;
    assert_eq!(r.status, StatusCode::PERMANENT_REDIRECT);
    // Only on the share host, and only with the right token.
    assert_eq!(
        send(
            &hub.public,
            public_get("docs.test", &format!("/s/{token}/"))
        )
        .await
        .status,
        StatusCode::NOT_FOUND
    );
    let flipped = if token.ends_with('A') { 'B' } else { 'A' };
    let wrong = format!("{}{flipped}", &token[..42]);
    assert_ne!(wrong, token);
    assert_eq!(
        send(
            &hub.public,
            public_get("share.test", &format!("/s/{wrong}/"))
        )
        .await
        .status,
        StatusCode::NOT_FOUND
    );

    let id = hub.store.shares(&SiteSlug::new("secret").unwrap()).unwrap()[0]
        .id
        .clone();
    let r = send(
        &hub.app,
        form(&hub, &format!("/artifacts/secret/shares/{id}/revoke"), &[]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert_eq!(
        send(
            &hub.public,
            public_get("share.test", &format!("/s/{token}/"))
        )
        .await
        .status,
        StatusCode::NOT_FOUND
    );

    // An expired link stops.
    let old = "E".repeat(43);
    hub.store
        .create_share(
            &Publisher::Owner,
            &SiteSlug::new("secret").unwrap(),
            ShareLink {
                id: "old".into(),
                token_hash: Sha256::digest(old.as_bytes()).into(),
                version: None,
                expires_at: Some(1),
                password: None,
                pw_epoch: 0,
                label: String::new(),
                created_at: 0,
                revoked: false,
            },
        )
        .unwrap();
    assert_eq!(
        send(&hub.public, public_get("share.test", &format!("/s/{old}/")))
            .await
            .status,
        StatusCode::NOT_FOUND
    );
}

fn unlock(token: &str, password: &str) -> Request<Body> {
    Request::post(format!("/s/{token}/__unlock"))
        .header(header::HOST, "share.test")
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!("password={}", urlencode(password))))
        .unwrap()
}

#[tokio::test]
async fn a_password_link_unlocks_with_a_signed_grant_not_a_cookie() {
    let hub = hub();
    turn_on(&hub).await;
    published(
        &hub,
        "secret",
        &[("index.html", b"<p>locked words</p>"), ("a.css", b"p{}")],
    )
    .await;
    let token = make_link(&hub, "secret", &[("password", "correct horse")]).await;

    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/")),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.text().contains("Password needed"));
    assert!(!r.text().contains("locked words"));
    assert!(
        r.header("content-security-policy")
            .contains("default-src 'none'")
    );
    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/a.css")),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);

    let r = send(&hub.public, unlock(&token, "wrong")).await;
    assert_eq!(r.status, StatusCode::FORBIDDEN);
    let r = send(&hub.public, unlock(&token, "correct horse")).await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert_eq!(r.header("set-cookie"), "");
    let to = r.header("location");
    assert!(to.starts_with(&format!("/s/{token}/~")), "{to}");
    let r = send(&hub.public, public_get("share.test", &to)).await;
    assert_eq!(r.status, StatusCode::OK);
    assert!(r.text().contains("locked words"));
    let r = send(&hub.public, public_get("share.test", &format!("{to}a.css"))).await;
    assert_eq!(r.status, StatusCode::OK);

    // A tampered grant is no grant.
    let grant = to
        .trim_start_matches(&format!("/s/{token}/~"))
        .trim_end_matches('/');
    let mut bad = grant.as_bytes().to_vec();
    bad[20] = if bad[20] == b'A' { b'B' } else { b'A' };
    let bad = String::from_utf8(bad).unwrap();
    let r = send(
        &hub.public,
        public_get("share.test", &format!("/s/{token}/~{bad}/")),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert_eq!(r.header("location"), format!("/s/{token}/"));

    // Five tries per link per 15 minutes; two are spent.
    for _ in 0..3 {
        assert_eq!(
            send(&hub.public, unlock(&token, "nope")).await.status,
            StatusCode::FORBIDDEN
        );
    }
    assert_eq!(
        send(&hub.public, unlock(&token, "correct horse"))
            .await
            .status,
        StatusCode::TOO_MANY_REQUESTS
    );
}

#[tokio::test]
async fn without_the_listener_public_and_links_are_refused() {
    let hub = hub_with(false);
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    let r = send(
        &hub.app,
        form(
            &hub,
            "/artifacts/site/visibility",
            &[("visibility", "public")],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST, "{}", r.text());
    let r = send(&hub.app, form(&hub, "/artifacts/site/shares", &[])).await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST);
    let r = send(
        &hub.app,
        form(&hub, "/artifacts/domains", &[("name", "docs.test")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST);
    let page = send(&hub.app, get(&hub, "/artifacts/site?tab=sharing"))
        .await
        .text();
    assert!(
        page.contains("value=\"public\" aria-pressed=\"false\" disabled"),
        "{page}"
    );
}

// ---------------------------------------------------------------- uploads

#[tokio::test]
async fn uploads_need_the_owner() {
    let hub = hub();
    turn_on(&hub).await;
    let anon = Request::post("/artifacts/upload/start")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from("{\"slug\":\"x\",\"files\":[]}"))
        .unwrap();
    assert_eq!(send(&hub.app, anon).await.status, StatusCode::FORBIDDEN);
    let mut no_csrf = owner_call(
        &hub,
        "POST",
        "/artifacts/upload/start",
        "application/json",
        b"{\"slug\":\"x\",\"files\":[]}".to_vec(),
    );
    no_csrf.headers_mut().remove("x-mixtape-csrf");
    assert_eq!(send(&hub.app, no_csrf).await.status, StatusCode::FORBIDDEN);
    let mut cross = owner_call(
        &hub,
        "POST",
        "/artifacts/upload/start",
        "application/json",
        b"{\"slug\":\"x\",\"files\":[]}".to_vec(),
    );
    cross
        .headers_mut()
        .insert(header::ORIGIN, "https://evil.test".parse().unwrap());
    assert_eq!(send(&hub.app, cross).await.status, StatusCode::FORBIDDEN);
    // A blob whose bytes don't hash to its name is refused.
    let r = send(
        &hub.app,
        owner_call(
            &hub,
            "PUT",
            &format!("/artifacts/upload/blob/{}", "ab".repeat(32)),
            "application/octet-stream",
            b"x".to_vec(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST, "{}", r.text());
}

/// A body that notes whether anything read it.
struct Watched(Arc<std::sync::atomic::AtomicBool>);

impl http_body::Body for Watched {
    type Data = axum::body::Bytes;
    type Error = std::io::Error;

    fn poll_frame(
        self: std::pin::Pin<&mut Self>,
        _: &mut std::task::Context<'_>,
    ) -> std::task::Poll<Option<Result<http_body::Frame<Self::Data>, Self::Error>>> {
        self.0.store(true, std::sync::atomic::Ordering::SeqCst);
        std::task::Poll::Ready(Some(Ok(http_body::Frame::data(
            axum::body::Bytes::from_static(b"x"),
        ))))
    }
}

#[tokio::test]
async fn an_upload_without_the_owners_session_is_refused_before_its_body_is_read() {
    let hub = hub();
    turn_on(&hub).await;
    for path in [
        format!("/artifacts/upload/blob/{}", "ab".repeat(32)),
        "/artifacts/upload/zip?slug=x".to_owned(),
    ] {
        for csrf in [false, true] {
            let read = Arc::new(std::sync::atomic::AtomicBool::new(false));
            let mut req = Request::builder()
                .method(if path.contains("blob") { "PUT" } else { "POST" })
                .uri(&path)
                .header("tailscale-user-login", LOGIN)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/octet-stream");
            if csrf {
                // A CSRF header with no session cookie is no session.
                req = req.header("x-mixtape-csrf", &hub.csrf);
            }
            let req = req.body(Body::new(Watched(Arc::clone(&read)))).unwrap();
            let r = send(&hub.app, req).await;
            assert_eq!(r.status, StatusCode::FORBIDDEN, "{path}");
            assert!(
                !read.load(std::sync::atomic::Ordering::SeqCst),
                "{path}: the body was read"
            );
        }
    }
}

#[tokio::test]
async fn the_built_in_mcp_server_refuses_an_unknown_token_before_reading_the_body() {
    let hub = hub();
    turn_on(&hub).await;
    for auth in [None, Some("Bearer not-a-token")] {
        let read = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let mut req = Request::post("/gateway/mixtape")
            .header("tailscale-user-login", LOGIN)
            .header(header::CONTENT_TYPE, "application/json");
        if let Some(a) = auth {
            req = req.header(header::AUTHORIZATION, a);
        }
        let req = req.body(Body::new(Watched(Arc::clone(&read)))).unwrap();
        let r = send(&hub.app, req).await;
        assert!(
            matches!(r.status, StatusCode::UNAUTHORIZED | StatusCode::NOT_FOUND),
            "{auth:?}: {}",
            r.status
        );
        assert!(!read.load(std::sync::atomic::Ordering::SeqCst), "{auth:?}");
    }
}

#[tokio::test]
async fn the_hub_and_share_hosts_are_never_a_custom_domain() {
    let hub = hub();
    turn_on(&hub).await;
    for name in [
        "hub.test",
        "x.hub.test",
        "*.hub.test",
        "share.test",
        "*.share.test",
    ] {
        let mut req = form(
            &hub,
            "/artifacts/domains",
            &[("name", name), ("target", "all")],
        );
        req.headers_mut()
            .insert(header::ACCEPT, "application/json".parse().unwrap());
        let r = send(&hub.app, req).await;
        assert_eq!(r.status, StatusCode::BAD_REQUEST, "{name}: {}", r.text());
        assert!(
            r.text().contains("own address or the share host"),
            "{}",
            r.text()
        );
    }
    assert_eq!(hub.store.domains().unwrap(), Vec::new());
    let r = send(
        &hub.app,
        form(
            &hub,
            "/artifacts/domains",
            &[("name", "docs.test"), ("target", "all")],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
}

#[tokio::test]
async fn a_secret_refuses_the_publish() {
    let hub = hub();
    turn_on(&hub).await;
    let key = concat!("gh", "p_", "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5");
    let page = format!("<p>token = {key}</p>\n");
    let r = publish(&hub, "leak", &[("index.html", page.as_bytes())]).await;
    assert_eq!(r.status, StatusCode::UNPROCESSABLE_ENTITY, "{}", r.text());
    assert!(!r.text().contains(key), "the secret is never repeated");
    assert!(
        hub.store
            .get(&SiteSlug::new("leak").unwrap())
            .unwrap()
            .is_none()
    );
}

#[tokio::test]
async fn a_version_exports_as_a_zip_that_publishes_again() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    let r = send(&hub.app, get(&hub, "/artifacts/site/export.zip?v=1")).await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(r.header("content-type"), "application/zip");
    assert_eq!(
        r.header("content-disposition"),
        "attachment; filename=\"site-v1.zip\""
    );
    assert_eq!(&r.body[..4], b"PK\x03\x04");

    let up = send(
        &hub.app,
        owner_call(
            &hub,
            "POST",
            "/artifacts/upload/zip?slug=copy&title=Copy",
            "application/zip",
            r.body.clone(),
        ),
    )
    .await;
    assert_eq!(up.status, StatusCode::OK, "{}", up.text());
    let p: serde_json::Value = serde_json::from_slice(&up.body).unwrap();
    assert_eq!(p["slug"], "copy");
    let copy = send(&hub.app, get(&hub, "/a/copy/app.js")).await;
    assert_eq!(copy.text(), "console.log('hi')");

    // Not a zip at all.
    let bad = send(
        &hub.app,
        owner_call(
            &hub,
            "POST",
            "/artifacts/upload/zip?slug=bad",
            "application/zip",
            b"nope".to_vec(),
        ),
    )
    .await;
    assert_eq!(bad.status, StatusCode::BAD_REQUEST);
}

#[tokio::test]
async fn versions_promote_and_delete_restore() {
    let hub = hub();
    turn_on(&hub).await;
    published(&hub, "site", SITE).await;
    published(&hub, "site", &[("index.html", b"v2")]).await;
    assert_eq!(send(&hub.app, get(&hub, "/a/site/")).await.text(), "v2");
    let r = send(
        &hub.app,
        form(&hub, "/artifacts/site/promote", &[("version", "1")]),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert!(
        send(&hub.app, get(&hub, "/a/site/"))
            .await
            .text()
            .contains("Hello")
    );

    let r = send(
        &hub.app,
        form(
            &hub,
            "/artifacts/site/comments",
            &[
                ("version", "1"),
                ("path", "index.html"),
                ("body", "Tighten the title"),
            ],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
    let page = send(&hub.app, get(&hub, "/artifacts/site?tab=comments"))
        .await
        .text();
    assert!(page.contains("Tighten the title"));

    let r = send(&hub.app, form(&hub, "/artifacts/site/delete", &[])).await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert_eq!(
        send(&hub.app, get(&hub, "/a/site/")).await.status,
        StatusCode::NOT_FOUND
    );
    let list = send(&hub.app, get(&hub, "/artifacts")).await.text();
    assert!(list.contains("Recently deleted"));
    let r = send(&hub.app, form(&hub, "/artifacts/site/restore", &[])).await;
    assert_eq!(r.status, StatusCode::SEE_OTHER);
    assert_eq!(
        send(&hub.app, get(&hub, "/a/site/")).await.status,
        StatusCode::OK
    );
}

// ---------------------------------------------------------------- guided UI setup & public.json

#[derive(Debug, Default)]
struct StubListener {
    calls: std::sync::Mutex<Vec<Option<std::net::SocketAddr>>>,
    fail_next: std::sync::Mutex<Option<String>>,
    fail_for: std::sync::Mutex<Option<(Option<std::net::SocketAddr>, String)>>,
}

impl StubListener {
    fn calls(&self) -> Vec<Option<std::net::SocketAddr>> {
        self.calls.lock().unwrap().clone()
    }

    fn set_fail(&self, msg: Option<&str>) {
        *self.fail_next.lock().unwrap() = msg.map(str::to_owned);
    }

    fn set_fail_for(&self, target: Option<std::net::SocketAddr>, msg: &str) {
        *self.fail_for.lock().unwrap() = Some((target, msg.to_owned()));
    }
}

impl mixtape_web::PublicListenerControl for StubListener {
    fn apply(
        &self,
        _state: AppState,
        bind: Option<std::net::SocketAddr>,
    ) -> std::pin::Pin<Box<dyn std::future::Future<Output = Result<(), String>> + Send + '_>> {
        let fail = self.fail_next.lock().unwrap().take().or_else(|| {
            let mut slot = self.fail_for.lock().unwrap();
            if slot.as_ref().is_some_and(|(want, _)| *want == bind) {
                slot.take().map(|(_, m)| m)
            } else {
                None
            }
        });
        Box::pin(async move {
            if let Some(msg) = fail {
                return Err(msg);
            }
            self.calls.lock().unwrap().push(bind);
            Ok(())
        })
    }
}

struct ManagedHub {
    tmp: tempfile::TempDir,
    home: std::path::PathBuf,
    app: axum::Router,
    public: axum::Router,
    state: AppState,
    store: Arc<FsArtifactStore>,
    ctrl: Arc<StubListener>,
    cookie: String,
    csrf: String,
    cli_token: String,
    agent_token: String,
}

fn managed_hub(
    config: ArtifactConfig,
    bind_from_file: bool,
    public_url_from_file: bool,
) -> ManagedHub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(&knowledge, &["config", "user.email", "test@example.com"]);
    fs::write(knowledge.join("AGENTS.md"), "# Rules\n").unwrap();
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);
    let sources = Sources {
        home: home.clone(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let state_dir = home.join("state");
    let writer = Writer::open(ORIGIN, &state_dir, Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let (_, cli_token) = writer.tokens.create("workstation").unwrap();
    let paired = writer.clients.pair("box", "owner", None).unwrap();
    let store =
        Arc::new(FsArtifactStore::open(&state_dir.join("artifacts"), 50 << 20, [7; 32]).unwrap());
    let ctrl = Arc::new(StubListener::default());
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer))
        .with_artifacts(store.clone(), config)
        .with_artifact_file_locks(bind_from_file, public_url_from_file)
        .with_public_listener_control(ctrl.clone());
    ManagedHub {
        tmp,
        home,
        app: serve::hub(state.clone(), LOGIN),
        public: public_router(state.clone()),
        state,
        store,
        ctrl,
        cookie,
        csrf,
        cli_token,
        agent_token: paired.token,
    }
}

fn mget(hub: &ManagedHub, path: &str) -> Request<Body> {
    Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, &hub.cookie)
        .body(Body::empty())
        .unwrap()
}

fn mform(hub: &ManagedHub, path: &str, fields: &[(&str, &str)]) -> Request<Body> {
    let mut all = vec![("csrf", hub.csrf.as_str())];
    all.extend_from_slice(fields);
    let body: String = all
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(body))
        .unwrap()
}

#[tokio::test]
async fn settings_and_pages_show_guided_setup_even_when_listener_is_off() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    let on = send(
        &hub.app,
        mform(&hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER);

    // Settings -> Artifacts shows Open Artifacts, Manage domains, and Public serving form.
    let settings = send(&hub.app, mget(&hub, "/settings")).await;
    assert_eq!(settings.status, StatusCode::OK);
    let html = settings.text();
    assert!(html.contains("Open Artifacts →"), "{html}");
    assert!(html.contains("Manage domains →"), "{html}");
    assert!(
        html.contains("action=\"/settings/artifacts/public\""),
        "{html}"
    );
    assert!(html.contains("value=\"127.0.0.1:8787\""), "{html}");
    assert!(html.contains("Turn on public listener"), "{html}");
    assert!(
        !html.contains("Not set up: artifact_bind in hub.toml"),
        "passive dead-end copy should be replaced"
    );

    // /artifacts always shows the Domains link even when listener is off.
    let list = send(&hub.app, mget(&hub, "/artifacts")).await.text();
    assert!(
        list.contains("href=\"/artifacts/domains\">Domains</a>"),
        "{list}"
    );

    // /artifacts/domains shows Step 1 guided setup when listener is off.
    let domains_page = send(&hub.app, mget(&hub, "/artifacts/domains"))
        .await
        .text();
    assert!(
        domains_page.contains("Turn on the public listener"),
        "{domains_page}"
    );
    assert!(
        domains_page.contains("Enable public listener"),
        "{domains_page}"
    );
    assert!(
        domains_page.contains("value=\"127.0.0.1:8787\""),
        "{domains_page}"
    );

    // Publish an artifact and check its Sharing tab while listener is off.
    let hub_shim = Hub {
        _tmp: tempfile::tempdir().unwrap(),
        app: hub.app.clone(),
        public: hub.public.clone(),
        store: hub.store.clone(),
        cookie: hub.cookie.clone(),
        csrf: hub.csrf.clone(),
    };
    published(&hub_shim, "demo", SITE).await;
    let sharing = send(&hub.app, mget(&hub, "/artifacts/demo?tab=sharing"))
        .await
        .text();
    assert!(sharing.contains("Set up custom domains →"), "{sharing}");
    assert!(
        sharing.contains("href=\"/artifacts/domains?target=demo\""),
        "{sharing}"
    );
    assert!(sharing.contains("Settings → Artifacts"), "{sharing}");
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // full end-to-end UI setup, reload, rollback, and disable flow
async fn ui_public_listener_enables_live_persists_0600_reloads_and_disables() {
    use std::os::unix::fs::PermissionsExt as _;

    let hub = managed_hub(ArtifactConfig::default(), false, false);
    let on = send(
        &hub.app,
        mform(&hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER);

    // Enable live from /artifacts/domains with ?target=demo carried along.
    let r = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[
                ("action", "enable"),
                ("bind", "127.0.0.1:8787"),
                ("public_url", "https://Share.Example.org/"),
                ("next", "/artifacts/domains?target=demo"),
            ],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::SEE_OTHER, "{}", r.text());
    assert_eq!(
        r.header("location"),
        "/artifacts/domains?target=demo&flash=listener_on"
    );
    assert_eq!(
        hub.ctrl.calls(),
        vec![Some("127.0.0.1:8787".parse().unwrap())]
    );
    let cfg = hub.state.artifact_config();
    assert_eq!(cfg.bind.as_deref(), Some("127.0.0.1:8787"));
    assert_eq!(cfg.public_url.as_deref(), Some("https://share.example.org"));

    // Persisted atomically at <state_dir>/artifacts/public.json with mode 0600.
    let public_json = hub.home.join("state/artifacts/public.json");
    let meta = fs::symlink_metadata(&public_json).unwrap();
    assert!(meta.is_file() && !meta.file_type().is_symlink());
    assert_eq!(meta.permissions().mode() & 0o777, 0o600);
    let saved_text = fs::read_to_string(&public_json).unwrap();
    assert!(saved_text.contains("127.0.0.1:8787"), "{saved_text}");
    assert!(
        saved_text.contains("https://share.example.org"),
        "{saved_text}"
    );

    // Immediately usable without restart: publish, add domain, create share link.
    let hub_shim = Hub {
        _tmp: tempfile::tempdir().unwrap(),
        app: hub.app.clone(),
        public: hub.public.clone(),
        store: hub.store.clone(),
        cookie: hub.cookie.clone(),
        csrf: hub.csrf.clone(),
    };
    published(&hub_shim, "demo", SITE).await;

    // /artifacts/domains?target=demo pre-selects demo and shows collapsible listener settings.
    let domains_html = send(&hub.app, mget(&hub, "/artifacts/domains?target=demo"))
        .await
        .text();
    assert!(
        domains_html.contains("<option value=\"demo\" selected>"),
        "{domains_html}"
    );
    assert!(
        domains_html.contains("Public listener settings"),
        "{domains_html}"
    );

    // Sharing tab now shows inline Add domain form.
    let sharing_on = send(&hub.app, mget(&hub, "/artifacts/demo?tab=sharing"))
        .await
        .text();
    assert!(
        sharing_on.contains("id=\"add-artifact-domain\""),
        "{sharing_on}"
    );
    assert!(sharing_on.contains("Add domain"), "{sharing_on}");

    // Add a custom domain directly from the artifact's Sharing tab form.
    let add = send(
        &hub.app,
        mform(
            &hub,
            "/artifacts/domains",
            &[("name", "demo.example.org"), ("target", "demo")],
        ),
    )
    .await;
    assert_eq!(add.status, StatusCode::SEE_OTHER, "{}", add.text());
    assert_eq!(
        add.header("location"),
        "/artifacts/domains?d=demo.example.org&flash=added"
    );

    // /artifacts now shows Domains (1), and Settings shows domain counts.
    let list_html = send(&hub.app, mget(&hub, "/artifacts")).await.text();
    assert!(list_html.contains("Domains (1)"), "{list_html}");
    let settings_html = send(&hub.app, mget(&hub, "/settings")).await.text();
    assert!(settings_html.contains("0 live of 1"), "{settings_html}");

    // Simulate a hub restart: a fresh AppState with default ArtifactConfig reloads public.json!
    let sources_reloaded = Sources {
        home: hub.home.clone(),
        knowledge: hub.home.join("Knowledge"),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer_reloaded =
        Writer::open(ORIGIN, &hub.home.join("state"), Duration::from_mins(30)).unwrap();
    let reloaded = AppState::new(
        sources_reloaded,
        "test-hub",
        Vec::new(),
        Some(writer_reloaded),
    )
    .with_artifacts(hub.store.clone(), ArtifactConfig::default());
    assert_eq!(reloaded.artifact_bind().as_deref(), Some("127.0.0.1:8787"));
    assert_eq!(
        reloaded.artifact_config().public_url.as_deref(),
        Some("https://share.example.org")
    );

    // Rebind failure leaves previous live config and disk file untouched!
    hub.ctrl.set_fail(Some(
        "Could not bind 127.0.0.1:9999: address already in use",
    ));
    let bad_rebind = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[
                ("action", "save"),
                ("bind", "127.0.0.1:9999"),
                ("public_url", "https://other.example.org"),
            ],
        ),
    )
    .await;
    assert_eq!(bad_rebind.status, StatusCode::BAD_REQUEST);
    assert!(bad_rebind.text().contains("address already in use"));
    assert_eq!(hub.state.artifact_bind().as_deref(), Some("127.0.0.1:8787"));
    assert!(
        fs::read_to_string(&public_json)
            .unwrap()
            .contains("127.0.0.1:8787")
    );

    // Turning off stops the listener cleanly and persists bind=None.
    let off = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[("action", "disable"), ("next", "/artifacts/domains")],
        ),
    )
    .await;
    assert_eq!(off.status, StatusCode::SEE_OTHER, "{}", off.text());
    assert_eq!(
        off.header("location"),
        "/artifacts/domains?flash=listener_off"
    );
    assert_eq!(hub.state.artifact_bind(), None);
    assert_eq!(hub.ctrl.calls().last(), Some(&None));
    let _ = &hub.tmp;
}

#[tokio::test]
async fn ui_public_listener_enforces_security_guardrails_and_auth() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    let on = send(
        &hub.app,
        mform(&hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER);

    // Seed a custom domain to verify collision checks.
    let d = Domain {
        name: DomainName::parse("docs.example.org").unwrap(),
        challenge: "abc".into(),
        status: DomainStatus::Active,
        target: DomainTarget::AllPublic,
        checked_at: None,
    };
    hub.store.upsert_domain(&Publisher::Owner, d).unwrap();

    // Reject non-loopback binds, privileged ports, bad public_url, hub-host & domain collisions.
    for (bind, url, why) in [
        ("0.0.0.0:8787", "", "wildcard IPv4"),
        ("[::]:8787", "", "wildcard IPv6"),
        ("192.168.1.20:8787", "", "LAN IP"),
        ("127.0.0.1:80", "", "privileged port 80"),
        ("[::1]:443", "", "privileged port 443"),
        ("127.0.0.1:8787", "http://share.example.org", "non-https"),
        (
            "127.0.0.1:8787",
            "https://share.example.org/extra",
            "path in public_url",
        ),
        (
            "127.0.0.1:8787",
            "https://user:pass@share.example.org",
            "credentials",
        ),
        ("127.0.0.1:8787", "https://127.0.0.1", "IP literal"),
        ("127.0.0.1:8787", "https://localhost", "localhost"),
        ("127.0.0.1:8787", "https://hub.test", "hub host collision"),
        (
            "127.0.0.1:8787",
            "https://sub.hub.test",
            "hub subdomain collision",
        ),
        (
            "127.0.0.1:8787",
            "https://docs.example.org",
            "custom domain collision",
        ),
    ] {
        let r = send(
            &hub.app,
            mform(
                &hub,
                "/settings/artifacts/public",
                &[("action", "enable"), ("bind", bind), ("public_url", url)],
            ),
        )
        .await;
        assert_eq!(
            r.status,
            StatusCode::BAD_REQUEST,
            "{why}: got {} ({})",
            r.status,
            r.text()
        );
    }
    assert_eq!(hub.ctrl.calls(), Vec::new());

    // Missing CSRF -> 403.
    let no_csrf = Request::post("/settings/artifacts/public")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from("action=enable&bind=127.0.0.1%3A8787"))
        .unwrap();
    assert_eq!(send(&hub.app, no_csrf).await.status, StatusCode::FORBIDDEN);

    // Cross-origin -> 403.
    let mut cross = mform(
        &hub,
        "/settings/artifacts/public",
        &[("action", "enable"), ("bind", "127.0.0.1:8787")],
    );
    cross
        .headers_mut()
        .insert(header::ORIGIN, "https://evil.example".parse().unwrap());
    assert_eq!(send(&hub.app, cross).await.status, StatusCode::FORBIDDEN);

    // CLI bearer token or machine/agent bearer token (without owner session) -> 403!
    for token in [&hub.cli_token, &hub.agent_token] {
        let bearer = Request::post("/settings/artifacts/public")
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .body(Body::from("action=enable&bind=127.0.0.1%3A8787"))
            .unwrap();
        assert_eq!(send(&hub.app, bearer).await.status, StatusCode::FORBIDDEN);
    }
    let _ = &hub.tmp;
}

#[tokio::test]
async fn hub_toml_locked_public_settings_cannot_be_overwritten_from_ui() {
    let hub = managed_hub(
        ArtifactConfig {
            bind: Some("127.0.0.1:8787".into()),
            public_url: Some("https://share.test".into()),
            dns_resolver: None,
        },
        true,
        true,
    );
    let on = send(
        &hub.app,
        mform(&hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER);

    let settings = send(&hub.app, mget(&hub, "/settings")).await.text();
    assert!(settings.contains("Set in server config"), "{settings}");
    assert!(settings.contains("Configured in hub.toml"), "{settings}");
    assert!(
        !settings.contains("action=\"/settings/artifacts/public\""),
        "fully file-locked config shows read-only rows"
    );

    let r = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[("action", "enable"), ("bind", "127.0.0.1:9999")],
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST);
    assert!(r.text().contains("hub.toml"), "{}", r.text());

    let off = send(
        &hub.app,
        mform(&hub, "/settings/artifacts/public", &[("action", "disable")]),
    )
    .await;
    assert_eq!(off.status, StatusCode::BAD_REQUEST);
    assert_eq!(hub.state.artifact_bind().as_deref(), Some("127.0.0.1:8787"));
    let _ = &hub.tmp;
}

#[tokio::test]
async fn passkey_only_mode_rejects_unauthenticated_public_listener_post_with_401() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    let passkey_app = mixtape_web::router(hub.state.clone(), mixtape_web::Access::passkey_only());

    // Even with a Tailscale header, passkey-only mode fails closed with 401 before handler runs.
    let req = Request::post("/settings/artifacts/public")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from("action=enable&bind=127.0.0.1%3A8787"))
        .unwrap();
    let res = send(&passkey_app, req).await;
    assert_eq!(res.status, StatusCode::UNAUTHORIZED, "{}", res.text());
    assert_eq!(hub.ctrl.calls(), Vec::new());
    let _ = &hub.tmp;
}

#[tokio::test]
async fn public_json_write_failure_rolls_back_listener_and_handles_double_failure() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    let on = send(
        &hub.app,
        mform(&hub, "/settings/artifacts", &[("mode", "on")]),
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER);

    let enable = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[("action", "enable"), ("bind", "127.0.0.1:8787")],
        ),
    )
    .await;
    assert_eq!(enable.status, StatusCode::SEE_OTHER, "{}", enable.text());
    let addr1: std::net::SocketAddr = "127.0.0.1:8787".parse().unwrap();
    let addr2: std::net::SocketAddr = "127.0.0.1:8788".parse().unwrap();
    let addr3: std::net::SocketAddr = "127.0.0.1:8789".parse().unwrap();

    // Place a symlink at public.json so save_public_settings fails after listener rebinds.
    let public_json = hub.home.join("state/artifacts/public.json");
    let decoy = hub.home.join("decoy.json");
    fs::write(&decoy, "{}").unwrap();
    fs::remove_file(&public_json).unwrap();
    std::os::unix::fs::symlink(&decoy, &public_json).unwrap();

    // Part A: persist fails, rollback to 127.0.0.1:8787 succeeds -> live bind stays 127.0.0.1:8787.
    let fail_save = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[("action", "save"), ("bind", "127.0.0.1:8788")],
        ),
    )
    .await;
    assert_eq!(fail_save.status, StatusCode::BAD_REQUEST);
    assert!(fail_save.text().contains("symlink"), "{}", fail_save.text());
    assert_eq!(
        hub.ctrl.calls(),
        vec![Some(addr1), Some(addr2), Some(addr1)]
    );
    assert_eq!(hub.state.artifact_bind().as_deref(), Some("127.0.0.1:8787"));

    // Part B: persist fails AND rollback to 127.0.0.1:8787 fails -> stops newly bound listener
    // (None) and clears in-memory bind so state stays truthful to the live socket.
    hub.ctrl
        .set_fail_for(Some(addr1), "old port taken while rolling back");
    let double_fail = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[("action", "save"), ("bind", "127.0.0.1:8789")],
        ),
    )
    .await;
    assert_eq!(double_fail.status, StatusCode::BAD_REQUEST);
    assert_eq!(
        hub.ctrl.calls(),
        vec![Some(addr1), Some(addr2), Some(addr1), Some(addr3), None]
    );
    assert_eq!(hub.state.artifact_bind(), None);
    let _ = &hub.tmp;
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // full on -> off -> on lifecycle across custom domain, share link, and ask
async fn public_router_returns_404_when_artifacts_off_even_while_listener_remains_bound() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    assert_eq!(
        send(
            &hub.app,
            mform(
                &hub,
                "/settings/artifacts/public",
                &[
                    ("action", "enable"),
                    ("bind", "127.0.0.1:8787"),
                    ("public_url", "https://share.test"),
                ],
            ),
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );

    let hub_shim = Hub {
        _tmp: tempfile::tempdir().unwrap(),
        app: hub.app.clone(),
        public: hub.public.clone(),
        store: hub.store.clone(),
        cookie: hub.cookie.clone(),
        csrf: hub.csrf.clone(),
    };
    published(&hub_shim, "site", SITE).await;
    hub.store
        .set_visibility(
            &Publisher::Owner,
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::Visibility::Public,
        )
        .unwrap();
    let d = Domain {
        name: DomainName::parse("docs.test").unwrap(),
        challenge: "c1".into(),
        status: DomainStatus::Active,
        target: DomainTarget::AllPublic,
        checked_at: None,
    };
    hub.store.upsert_domain(&Publisher::Owner, d).unwrap();
    let token = make_link(&hub_shim, "site", &[("label", "review")]).await;

    assert_eq!(
        send(&hub.public, public_get("docs.test", "/site/"))
            .await
            .status,
        StatusCode::OK
    );
    assert_eq!(
        send(
            &hub.public,
            public_get("share.test", &format!("/s/{token}/"))
        )
        .await
        .status,
        StatusCode::OK
    );

    // Toggle Artifacts OFF while the public listener stays bound.
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "off")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    assert_eq!(hub.state.artifact_bind().as_deref(), Some("127.0.0.1:8787"));
    for (host, path) in [
        ("docs.test", "/site/"),
        ("share.test", &format!("/s/{token}/")),
        (
            "127.0.0.1:8787",
            "/.well-known/mixtape-artifacts/ask?domain=docs.test",
        ),
    ] {
        assert_eq!(
            send(&hub.public, public_get(host, path)).await.status,
            StatusCode::NOT_FOUND,
            "{host}{path} must answer 404 while Artifacts is off"
        );
    }

    // Back ON: public serving resumes immediately.
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    assert_eq!(
        send(&hub.public, public_get("docs.test", "/site/"))
            .await
            .status,
        StatusCode::OK
    );
    let _ = &hub.tmp;
}

#[tokio::test]
async fn share_host_coexists_with_parent_wildcard_across_save_and_reload() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    assert_eq!(
        send(
            &hub.app,
            mform(
                &hub,
                "/settings/artifacts/public",
                &[
                    ("action", "enable"),
                    ("bind", "127.0.0.1:8787"),
                    ("public_url", "https://share.example.org"),
                ],
            ),
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );

    // Add parent wildcard `*.example.org` alongside `https://share.example.org`.
    let add = send(
        &hub.app,
        mform(
            &hub,
            "/artifacts/domains",
            &[("name", "*.example.org"), ("target", "all")],
        ),
    )
    .await;
    assert_eq!(add.status, StatusCode::SEE_OTHER, "{}", add.text());

    // Subsequent UI edit keeping `https://share.example.org` succeeds.
    let rebind = send(
        &hub.app,
        mform(
            &hub,
            "/settings/artifacts/public",
            &[
                ("action", "save"),
                ("bind", "127.0.0.1:8788"),
                ("public_url", "https://share.example.org"),
            ],
        ),
    )
    .await;
    assert_eq!(rebind.status, StatusCode::SEE_OTHER, "{}", rebind.text());

    // Hub restart reload preserves BOTH `bind` and `public_url`.
    let sources_reloaded = Sources {
        home: hub.home.clone(),
        knowledge: hub.home.join("Knowledge"),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer_reloaded =
        Writer::open(ORIGIN, &hub.home.join("state"), Duration::from_mins(30)).unwrap();
    let reloaded = AppState::new(
        sources_reloaded,
        "test-hub",
        Vec::new(),
        Some(writer_reloaded),
    )
    .with_artifacts(hub.store.clone(), ArtifactConfig::default());
    assert_eq!(reloaded.artifact_bind().as_deref(), Some("127.0.0.1:8788"));
    assert_eq!(
        reloaded.artifact_config().public_url.as_deref(),
        Some("https://share.example.org")
    );

    // Even when listener is turned off while a domain already exists, snippets keep a valid bind.
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts/public", &[("action", "disable")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    let domains_html = send(&hub.app, mget(&hub, "/artifacts/domains"))
        .await
        .text();
    assert!(
        domains_html.contains("reverse_proxy 127.0.0.1:8787"),
        "{domains_html}"
    );
    let _ = &hub.tmp;
}

#[tokio::test]
async fn human_upload_ui_on_artifacts_list_page() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );

    let list_html = send(&hub.app, mget(&hub, "/artifacts")).await.text();
    assert!(list_html.contains("data-art-drop"), "{list_html}");
    assert!(list_html.contains("data-art-files"), "{list_html}");
    assert!(list_html.contains("data-art-folder"), "{list_html}");
    assert!(
        list_html.contains(
            r#"<button class="button-ink art-pick" type="button" data-art-pick="files">Upload HTML / files</button>"#
        ),
        "{list_html}"
    );
    assert!(
        list_html.contains(
            r#"<button class="button-plain art-pick" type="button" data-art-pick="folder">Upload folder</button>"#
        ),
        "{list_html}"
    );
    assert!(
        list_html.contains(r#"<button class="button-ink" type="submit">Publish</button>"#),
        "{list_html}"
    );
    assert!(list_html.contains("data-art-target"), "{list_html}");
    assert!(
        list_html.contains(r#"data-art-target-opt="live" aria-pressed="true""#),
        "{list_html}"
    );
    assert!(
        list_html.contains(r#"data-art-target-opt="preview" aria-pressed="false""#),
        "{list_html}"
    );
    assert!(
        list_html.contains(
            "Upload new version on a public or shared artifact's page defaults to Preview."
        ),
        "{list_html}"
    );
    let _ = &hub.tmp;
}

#[tokio::test]
async fn upload_new_version_panel_on_artifact_detail_page() {
    let hub = hub();
    assert_eq!(
        send(
            &hub.app,
            form(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    published(&hub, "demo", SITE).await;

    let detail_html = send(&hub.app, get(&hub, "/artifacts/demo")).await.text();
    assert!(
        detail_html.contains("data-art-upload-toggle"),
        "{detail_html}"
    );
    assert!(detail_html.contains("Upload new version"), "{detail_html}");
    assert!(
        detail_html.contains(r#"data-art-bound-slug="demo""#),
        "{detail_html}"
    );
    assert!(
        detail_html.contains(r#"data-art-default-target="live""#),
        "private unshared artifact defaults to live: {detail_html}"
    );

    let signed_out = send(
        &hub.app,
        Request::get("/artifacts/demo")
            .header("tailscale-user-login", LOGIN)
            .body(Body::empty())
            .unwrap(),
    )
    .await
    .text();
    assert!(
        !signed_out.contains("data-art-upload-toggle"),
        "{signed_out}"
    );
    assert!(
        !signed_out.contains("data-art-upload-panel"),
        "{signed_out}"
    );

    // Public artifact defaults Upload new version to Preview.
    assert_eq!(
        send(
            &hub.app,
            form(
                &hub,
                "/artifacts/demo/visibility",
                &[("visibility", "public")]
            )
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    let public_detail = send(&hub.app, get(&hub, "/artifacts/demo")).await.text();
    assert!(
        public_detail.contains(r#"data-art-default-target="preview""#),
        "public artifact defaults Upload new version to preview: {public_detail}"
    );
    assert!(
        public_detail.contains(r#"data-art-target-opt="preview" aria-pressed="true""#),
        "{public_detail}"
    );

    let preview_flash = send(
        &hub.app,
        get(
            &hub,
            "/artifacts/demo?tab=preview&v=1&flash=published_preview",
        ),
    )
    .await
    .text();
    assert!(
        preview_flash.contains("Published to Preview"),
        "{preview_flash}"
    );
}

#[tokio::test]
async fn artifacts_pages_use_plain_english_copy_outside_advanced_cli() {
    let hub = managed_hub(ArtifactConfig::default(), false, false);
    assert_eq!(
        send(
            &hub.app,
            mform(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    let hub_shim = Hub {
        _tmp: tempfile::tempdir().unwrap(),
        app: hub.app.clone(),
        public: hub.public.clone(),
        store: hub.store.clone(),
        cookie: hub.cookie.clone(),
        csrf: hub.csrf.clone(),
    };
    published(&hub_shim, "demo", SITE).await;

    // Sharing tab tooltips have no raw hub.toml / artifact_bind / artifact_public_url jargon.
    let sharing_html = send(&hub.app, mget(&hub, "/artifacts/demo?tab=sharing"))
        .await
        .text();
    assert!(!sharing_html.contains("hub.toml"), "{sharing_html}");
    assert!(!sharing_html.contains("artifact_bind"), "{sharing_html}");
    assert!(
        !sharing_html.contains("artifact_public_url"),
        "{sharing_html}"
    );
    assert!(
        sharing_html.contains("Configure in Settings →"),
        "{sharing_html}"
    );

    // /artifacts/domains keeps primary copy free of hub.toml/CLI jargon and tucks it into Advanced / CLI.
    let domains_html = send(&hub.app, mget(&hub, "/artifacts/domains"))
        .await
        .text();
    let (primary, advanced) = domains_html
        .split_once("Advanced / CLI")
        .expect("collapsed Advanced / CLI disclosure present");
    assert!(!primary.contains("hub.toml"), "{primary}");
    assert!(!primary.contains("artifact_bind"), "{primary}");
    assert!(!primary.contains("mxtp artifacts domains"), "{primary}");
    assert!(advanced.contains("hub.toml"), "{advanced}");
    assert!(advanced.contains("mxtp artifacts domains"), "{advanced}");

    // File-locked listener on /artifacts/domains says "managed by server config".
    let locked = managed_hub(
        ArtifactConfig {
            bind: Some("127.0.0.1:8787".into()),
            public_url: Some("https://share.test".into()),
            dns_resolver: None,
        },
        true,
        true,
    );
    assert_eq!(
        send(
            &locked.app,
            mform(&locked, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    let locked_domains = send(&locked.app, mget(&locked, "/artifacts/domains"))
        .await
        .text();
    let (locked_primary, _) = locked_domains
        .split_once("Advanced / CLI")
        .expect("collapsed Advanced / CLI disclosure present");
    assert!(
        locked_primary.contains("managed by server config"),
        "{locked_primary}"
    );
    assert!(!locked_primary.contains("hub.toml"), "{locked_primary}");
    let _ = (&hub.tmp, &locked.tmp);
}

#[tokio::test]
async fn upload_zip_honors_custom_message_and_preview_flag() {
    let hub = hub();
    assert_eq!(
        send(
            &hub.app,
            form(&hub, "/settings/artifacts", &[("mode", "on")])
        )
        .await
        .status,
        StatusCode::SEE_OTHER
    );
    published(&hub, "zip-demo", SITE).await;
    let exported = send(&hub.app, get(&hub, "/artifacts/zip-demo/export.zip")).await;
    assert_eq!(exported.status, StatusCode::OK);

    // Upload as Preview with a custom "What changed" note.
    let res = send(
        &hub.app,
        owner_call(
            &hub,
            "POST",
            "/artifacts/upload/zip?slug=zip-demo&title=Zip+demo&message=Tweaked+heading&preview=1",
            "application/zip",
            exported.body.clone(),
        ),
    )
    .await;
    assert_eq!(res.status, StatusCode::OK, "{}", res.text());
    let body: serde_json::Value = serde_json::from_slice(&res.body).unwrap();
    assert_eq!(body["version"], 2);
    assert_eq!(body["target"], "preview");

    let versions = send(&hub.app, get(&hub, "/artifacts/zip-demo?tab=versions"))
        .await
        .text();
    assert!(versions.contains("Tweaked heading"), "{versions}");
    assert!(versions.contains("Preview"), "{versions}");

    // preview=0 publishes Live.
    let live_res = send(
        &hub.app,
        owner_call(
            &hub,
            "POST",
            "/artifacts/upload/zip?slug=zip-demo&title=Zip+demo&preview=0",
            "application/zip",
            exported.body,
        ),
    )
    .await;
    assert_eq!(live_res.status, StatusCode::OK, "{}", live_res.text());
    let live_body: serde_json::Value = serde_json::from_slice(&live_res.body).unwrap();
    assert_eq!(live_body["version"], 3);
    assert_eq!(live_body["target"], "live");
}
