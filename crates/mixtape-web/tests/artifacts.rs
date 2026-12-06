//! Artifacts end to end through the real routers (decision 0111): the switch, publishing,
//! the sandboxed preview's headers, the hub's own CSP left alone, the public listener's
//! isolation (no hub routes, no cookies), public domains, share links with passwords,
//! grants, expiry, revocation and the rate limit, Caddy's `ask`, zip export and upload, and
//! the secret scan.

use std::fs;
use std::path::Path;
use std::process::Command;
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

mod serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const HUB_CSP: &str = "default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self' data:; connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'";
const PREVIEW_CSP: &str =
    "sandbox allow-scripts allow-forms allow-popups allow-downloads; frame-ancestors 'self'";

fn git(dir: &Path, args: &[&str]) {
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
}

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
    let wire: Vec<_> = files
        .iter()
        .map(|(p, b)| {
            serde_json::json!({ "path": p, "sha256": hex(&Sha256::digest(b)), "size": b.len() })
        })
        .collect();
    let start = serde_json::json!({ "slug": slug, "title": slug, "files": wire });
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
    for path in [
        "/artifacts",
        "/artifacts/domains",
        "/a/site/",
        "/artifacts/site",
    ] {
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
    assert!(home.contains("1 public"), "Home tile: {home}");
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
    assert_eq!(
        send(&hub.app, get(&hub, "/artifacts")).await.status,
        StatusCode::NOT_FOUND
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
    assert!(
        r.header("cache-control").contains("no-cache"),
        "live is revalidated"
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
    assert!(v1.header("cache-control").contains("immutable"));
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
    let wrong = format!("{}A", &token[..42]);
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
