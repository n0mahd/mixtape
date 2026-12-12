//! Unit and integration tests for standalone [`Access::PasskeyOnly`] mode (no Tailscale).

use std::time::Duration;

use axum::body::Body;
use axum::http::{Method, Request, StatusCode, header};
use mixtape_fs::Sources;
use mixtape_tailscale::Peer;
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use tokio::net::{TcpListener, TcpStream};
use tower::ServiceExt as _;

use crate::test_passkey::{Authenticator, Kind};
use crate::test_repo::{repo, send};
use crate::{Access, AppState, Writer, router};

const ORIGIN: &str = "https://hub.example.test";
const CANARY_SKILL: &str = "canary-secret-skill-9f8e7d";
const CANARY_NOTE: &str = "canary-memory-note-4c3b2a";

struct PasskeyHub {
    _knowledge: tempfile::TempDir,
    state_dir: tempfile::TempDir,
    state: AppState,
    app: axum::Router,
}

impl PasskeyHub {
    fn new(first_run: Duration) -> Self {
        let knowledge = repo(&[
            (
                &format!("skills/{CANARY_SKILL}/SKILL.md"),
                "---\nname: canary-secret-skill-9f8e7d\ndescription: top secret skill\n---\nBody\n",
            ),
            (
                &format!("memory/{CANARY_NOTE}.md"),
                "# Secret note\n\nPrivate memory contents.\n",
            ),
        ]);
        let state_dir = tempfile::tempdir().unwrap();
        let sources = Sources {
            home: state_dir.path().to_path_buf(),
            knowledge: knowledge.path().to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let writer = Writer::open(ORIGIN, state_dir.path(), first_run).unwrap();
        let state = AppState::new(sources, "secret-hub-name", Vec::new(), Some(writer));
        let app = router(state.clone(), Access::passkey_only());
        Self {
            _knowledge: knowledge,
            state_dir,
            state,
            app,
        }
    }

    async fn send(&self, req: Request<Body>) -> (StatusCode, axum::http::HeaderMap, String) {
        send(&self.app, req).await
    }

    fn cookie_from(headers: &axum::http::HeaderMap) -> Option<String> {
        headers
            .get_all(header::SET_COOKIE)
            .iter()
            .filter_map(|v| v.to_str().ok())
            .find_map(|s| s.split(';').next().map(str::to_owned))
    }

    fn csrf_from(&self, cookie_pair: &str) -> String {
        let mut h = axum::http::HeaderMap::new();
        h.insert(header::COOKIE, cookie_pair.parse().unwrap());
        self.state
            .writer
            .as_ref()
            .unwrap()
            .auth
            .session(&h)
            .expect("live session")
            .csrf
    }
}

#[tokio::test]
async fn unauthenticated_hub_pages_redirect_to_signin_and_leak_zero_catalog_content() {
    let hub = PasskeyHub::new(Duration::ZERO);

    for path in [
        "/",
        "/board",
        "/board/preview/laptop/att_01.html",
        "/skills",
        "/memory",
        "/mcp",
        "/settings",
        "/machines",
        "/cookies",
        "/artifacts",
        "/hooks",
        "/instructions",
        "/proposals",
    ] {
        let (status, headers, body) = hub
            .send(Request::get(path).body(Body::empty()).unwrap())
            .await;
        assert_eq!(
            status,
            StatusCode::SEE_OTHER,
            "{path} must redirect to /signin when unauthenticated"
        );
        let loc = headers
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        assert!(
            loc.starts_with("/signin?next="),
            "{path} redirected to unexpected location: {loc}"
        );
        assert!(
            !body.contains(CANARY_SKILL) && !body.contains(CANARY_NOTE),
            "{path} leaked catalog content in redirect body"
        );
    }

    // `/signin` renders cleanly without Tailscale wording or catalog/hub metadata leaks.
    let (status, _, body) = hub
        .send(Request::get("/signin").body(Body::empty()).unwrap())
        .await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("mxtp hub setup"), "{body}");
    assert!(
        !body.to_ascii_lowercase().contains("tailscale"),
        "/signin must not mention Tailscale in passkey-only mode: {body}"
    );
    assert!(
        !body.contains(CANARY_SKILL)
            && !body.contains(CANARY_NOTE)
            && !body.contains("secret-hub-name"),
        "/signin must not leak catalog or hub metadata"
    );

    // Non-GET mutations fail closed with 401 before reaching handlers.
    for path in [
        "/board/action",
        "/skills/new",
        "/settings",
        "/settings/passkey-window",
        "/settings/passkey-lock",
        "/send/start",
    ] {
        let (status, _, _) = hub
            .send(
                Request::builder()
                    .method(Method::POST)
                    .uri(path)
                    .header(header::ORIGIN, ORIGIN)
                    .body(Body::empty())
                    .unwrap(),
            )
            .await;
        assert_eq!(
            status,
            StatusCode::UNAUTHORIZED,
            "POST {path} must fail closed"
        );
    }
}

#[tokio::test]
async fn spoofing_tailscale_or_forwarded_headers_grants_zero_access() {
    let hub = PasskeyHub::new(Duration::from_mins(30));

    for path in [
        "/",
        "/board",
        "/board/preview/laptop/att_01.html",
        "/skills",
        "/memory",
        "/mcp",
        "/settings",
        "/machines",
    ] {
        let mut req = Request::get(path)
            .header("Tailscale-User-Login", "owner@github")
            .header("X-Forwarded-User", "owner@github")
            .header("X-Remote-User", "owner")
            .body(Body::empty())
            .unwrap();
        // Even if a local Unix peer UID were attached, passkey-only mode ignores it.
        req.extensions_mut()
            .insert(axum::extract::connect_info::MockConnectInfo(
                Peer::with_uid(0),
            ));
        let (status, headers, body) = hub.send(req).await;
        assert_eq!(
            status,
            StatusCode::SEE_OTHER,
            "{path} accepted spoofed headers"
        );
        assert!(
            headers
                .get(header::LOCATION)
                .and_then(|v| v.to_str().ok())
                .is_some_and(|l| l.starts_with("/signin?next="))
        );
        assert!(!body.contains(CANARY_SKILL) && !body.contains(CANARY_NOTE));
    }

    // Even with spoofed Tailscale headers and a non-zero first_run duration, anonymous
    // enrolment without a setup token is refused.
    let (status, _, _) = hub
        .send(
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .header("Tailscale-User-Login", "owner@github")
                .header("X-Forwarded-User", "owner@github")
                .body(Body::from(r#"{"name":"Attacker","token":"","grant":""}"#))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn anonymous_first_run_registration_is_refused_in_passkey_only_mode() {
    // Pass a generous first-run window to verify passkey-only mode enforces refusal on its own.
    let hub = PasskeyHub::new(Duration::from_mins(30));
    let (status, _, body) = hub
        .send(
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"name":"First","token":"","grant":""}"#))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
    assert!(body.contains("setup link"), "{body}");
    assert!(
        !hub.state.writer.as_ref().unwrap().signer.has_keys(),
        "no passkey may be enrolled without a setup token"
    );
}

async fn enrol_with_setup_token(hub: &PasskeyHub, token: &str, auth: &mut Authenticator) -> String {
    let (status, _, start_body) = hub
        .send(
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    json!({ "name": "Primary key", "token": token, "grant": "" }).to_string(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{start_body}");
    let started: Value = serde_json::from_str(&start_body).unwrap();
    let credential = auth.register(&started["options"]);
    let (status, headers, finish_body) = hub
        .send(
            Request::post("/auth/enrol/finish")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    json!({
                        "flow": started["flow"].as_str().unwrap(),
                        "credential": credential
                    })
                    .to_string(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{finish_body}");
    let set_cookie = headers
        .get(header::SET_COOKIE)
        .and_then(|v| v.to_str().ok())
        .expect("enrolment sets session cookie");
    assert!(set_cookie.contains("__Host-mixtape="), "{set_cookie}");
    assert!(set_cookie.contains("Secure"), "{set_cookie}");
    assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
    assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
    PasskeyHub::cookie_from(&headers).unwrap()
}

async fn sign_in_with_passkey(hub: &PasskeyHub, auth: &mut Authenticator, next: &str) -> String {
    let (status, _, start_body) = hub
        .send(
            Request::post("/auth/signin/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(json!({ "next": next }).to_string()))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{start_body}");
    let started: Value = serde_json::from_str(&start_body).unwrap();
    let assertion = auth.assert(&started["options"]);
    let (status, headers, finish_body) = hub
        .send(
            Request::post("/auth/signin/finish")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    json!({
                        "flow": started["flow"].as_str().unwrap(),
                        "credential": assertion
                    })
                    .to_string(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{finish_body}");
    PasskeyHub::cookie_from(&headers).unwrap()
}

async fn assert_authenticated_read_write(hub: &PasskeyHub, cookie: &str) -> String {
    for path in ["/", "/skills", "/memory", "/settings", "/machines"] {
        let (status, _, body) = hub
            .send(
                Request::get(path)
                    .header(header::COOKIE, cookie)
                    .body(Body::empty())
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::OK, "authenticated GET {path} failed");
        if path == "/skills" {
            assert!(body.contains(CANARY_SKILL));
        }
        if path == "/memory" {
            assert!(body.contains(CANARY_NOTE));
        }
        if path == "/machines" {
            assert!(!body.contains("Tailscale must be on"));
        }
    }
    let csrf = hub.csrf_from(cookie);
    let (status, headers, _) = hub
        .send(
            Request::post("/settings")
                .header(header::COOKIE, cookie)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}&push_after_save=1")))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
        Some("/settings?flash=saved")
    );
    csrf
}

#[tokio::test]
async fn setup_token_registers_first_passkey_consumes_token_and_full_lifecycle_works() {
    let hub = PasskeyHub::new(Duration::ZERO);
    let token =
        mixtape_signer::setup::issue(hub.state_dir.path(), Duration::from_mins(15)).unwrap();

    // Opening the setup link shows the enrolment page without Tailscale wording or leaks.
    let (status, _, body) = hub
        .send(
            Request::get(format!("/setup/{token}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("Create passkey"), "{body}");
    assert!(!body.to_ascii_lowercase().contains("tailscale"));
    assert!(!body.contains(CANARY_SKILL) && !body.contains("secret-hub-name"));

    let mut auth = Authenticator::new(7, Kind::Es256, ORIGIN);
    let cookie = enrol_with_setup_token(&hub, &token, &mut auth).await;

    // The setup token is consumed and cannot be reused.
    assert_eq!(
        hub.send(
            Request::get(format!("/setup/{token}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .0,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        hub.send(
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(
                    json!({ "name": "Replay", "token": token, "grant": "" }).to_string(),
                ))
                .unwrap(),
        )
        .await
        .0,
        StatusCode::FORBIDDEN
    );

    let csrf = assert_authenticated_read_write(&hub, &cookie).await;

    // Sign out clears the session and redirects to /signin; old cookie is rejected.
    let (status, headers, _) = hub
        .send(
            Request::post("/auth/signout")
                .header(header::COOKIE, &cookie)
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!("csrf={csrf}")))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
        Some("/signin")
    );
    assert!(
        headers
            .get(header::SET_COOKIE)
            .and_then(|v| v.to_str().ok())
            .is_some_and(|c| c.contains("Max-Age=0"))
    );

    let (status, headers, _) = hub
        .send(
            Request::get("/skills")
                .header(header::COOKIE, &cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
        Some("/signin?next=/skills")
    );

    // `/signin` shows Sign in with a passkey (no Tailscale wording); sign back in works.
    let (status, _, body) = hub
        .send(Request::get("/signin").body(Body::empty()).unwrap())
        .await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("Sign in with a passkey"), "{body}");
    assert!(!body.to_ascii_lowercase().contains("tailscale"));

    let fresh_cookie = sign_in_with_passkey(&hub, &mut auth, "/skills").await;
    let (status, _, body) = hub
        .send(
            Request::get("/skills")
                .header(header::COOKIE, &fresh_cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains(CANARY_SKILL));
}

async fn tcp_request(
    addr: std::net::SocketAddr,
    method: &str,
    path: &str,
    extra_headers: &str,
    body: &str,
) -> (u16, String) {
    let mut stream = TcpStream::connect(addr).await.unwrap();
    let content_len = if body.is_empty() {
        String::new()
    } else {
        format!("Content-Length: {}\r\n", body.len())
    };
    let raw = format!(
        "{method} {path} HTTP/1.1\r\nHost: {addr}\r\n{extra_headers}{content_len}Connection: close\r\n\r\n{body}"
    );
    stream.write_all(raw.as_bytes()).await.unwrap();
    let mut response = String::new();
    stream.read_to_string(&mut response).await.unwrap();
    let status = response[9..12].parse::<u16>().unwrap();
    (status, response)
}

#[tokio::test]
async fn bearer_token_apis_work_over_tcp_and_reject_unauthenticated_with_401() {
    let hub = PasskeyHub::new(Duration::ZERO);
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let app = hub.app.clone();
    let server = tokio::spawn(async move {
        axum::serve(listener, app).await.unwrap();
    });

    // Unauthenticated browser page over TCP redirects to /signin.
    let (status, resp) = tcp_request(addr, "GET", "/", "", "").await;
    assert_eq!(status, 303, "{resp}");
    assert!(resp.contains("location: /signin?next=/"), "{resp}");

    // Every bearer-authenticated API and MCP gateway route returns 401 without a token.
    for (method, path) in [
        ("GET", "/api/release"),
        ("GET", "/api/pending"),
        ("GET", "/api/proposals"),
        ("GET", "/api/cookies/policy"),
        ("GET", "/api/admin/cookies/discovered"),
        ("POST", "/api/board/report"),
        ("GET", "/api/admin/board"),
        ("GET", "/api/admin/skills"),
        ("GET", "/api/admin/machines"),
        ("POST", "/gateway/mixtape"),
        ("POST", "/gateway/all"),
    ] {
        let (status, resp) = tcp_request(addr, method, path, "", "").await;
        assert_eq!(
            status, 401,
            "{method} {path} over TCP must return 401 without a bearer token: {resp}"
        );
    }

    // Pairing over TCP rejects a wrong code, then succeeds with a valid one-time code.
    let (status, _) = tcp_request(
        addr,
        "POST",
        "/api/pair",
        "Content-Type: application/json\r\n",
        r#"{"code":"AAAA-BBBBBB","machine":"laptop","user":"alice"}"#,
    )
    .await;
    assert_eq!(status, 403);

    let code = mixtape_signer::setup::issue_pairing(hub.state_dir.path(), Duration::from_mins(15))
        .unwrap();
    let pair_body = json!({
        "code": code,
        "machine": "laptop",
        "user": "alice",
        "hub": ORIGIN,
    })
    .to_string();
    let (status, resp) = tcp_request(
        addr,
        "POST",
        "/api/pair",
        "Content-Type: application/json\r\n",
        &pair_body,
    )
    .await;
    assert_eq!(status, 200, "{resp}");
    let json_body = resp.split("\r\n\r\n").nth(1).unwrap();
    let paired: Value = serde_json::from_str(json_body).unwrap();
    let client_token = paired["token"].as_str().unwrap();

    // Paired client bearer token works over TCP.
    let (status, resp) = tcp_request(
        addr,
        "GET",
        "/api/release",
        &format!("Authorization: Bearer {client_token}\r\n"),
        "",
    )
    .await;
    assert_eq!(status, 204, "{resp}");

    // CLI admin bearer token works over TCP and sees the catalog.
    let (_, cli_token) = hub
        .state
        .writer
        .as_ref()
        .unwrap()
        .tokens
        .create("ci-workstation")
        .unwrap();
    let (status, resp) = tcp_request(
        addr,
        "GET",
        "/api/admin/skills",
        &format!("Authorization: Bearer {cli_token}\r\n"),
        "",
    )
    .await;
    assert_eq!(status, 200, "{resp}");
    assert!(resp.contains(CANARY_SKILL), "{resp}");

    server.abort();
}

#[test]
fn writer_open_accepts_https_and_localhost_and_rejects_plain_http_or_ip() {
    for url in [
        "https://hub.example.com",
        "https://hub.example.ts.net:7443",
        "http://localhost:7443",
    ] {
        let dir = tempfile::tempdir().unwrap();
        assert!(
            Writer::open(url, dir.path(), Duration::ZERO).is_ok(),
            "Writer::open should accept {url}"
        );
    }
    for bad in [
        "http://hub.example.com",
        "http://192.168.1.10:7443",
        "http://127.0.0.1:7443",
    ] {
        let dir = tempfile::tempdir().unwrap();
        assert!(
            Writer::open(bad, dir.path(), Duration::ZERO).is_err(),
            "Writer::open must reject {bad}"
        );
    }
}

fn publish_private_artifact(
    store: &mixtape_fs::artifacts::FsArtifactStore,
    slug: &str,
    html: &str,
) {
    use mixtape_core::artifacts::port::ArtifactStore as _;
    use mixtape_core::artifacts::wire::{PublishFinish, PublishStart, WireFile};
    use mixtape_core::artifacts::{Publisher, Target};
    use sha2::{Digest as _, Sha256};

    let sha =
        Sha256::digest(html.as_bytes())
            .iter()
            .fold(String::with_capacity(64), |mut out, b| {
                use std::fmt::Write as _;
                let _ = write!(out, "{b:02x}");
                out
            });
    let started = store
        .start(
            &Publisher::Owner,
            PublishStart {
                slug: slug.into(),
                title: Some(slug.into()),
                description: None,
                files: vec![WireFile {
                    path: "index.html".into(),
                    sha256: mixtape_core::artifacts::BlobId::parse(&sha).unwrap(),
                    size: html.len() as u64,
                }],
                config: None,
                message: None,
                target: Target::Live,
            },
        )
        .unwrap();
    for blob in &started.missing {
        let mut cursor = std::io::Cursor::new(html.as_bytes());
        store
            .put_blob(&Publisher::Owner, Some(blob), 1 << 20, &mut cursor)
            .unwrap();
    }
    store
        .finish(
            &Publisher::Owner,
            PublishFinish {
                draft: started.draft,
            },
        )
        .unwrap();
}

#[tokio::test]
async fn unauthenticated_artifact_preview_fails_closed_without_valid_hmac_grant() {
    use mixtape_fs::artifacts::FsArtifactStore;

    const ARTIFACT_CANARY: &str = "SECRET-PRIVATE-ARTIFACT-CANARY-778899";

    let knowledge = repo(&[("mixtape/artifacts.toml", "enabled = true\n")]);
    let state_dir = tempfile::tempdir().unwrap();
    let sources = Sources {
        home: state_dir.path().to_path_buf(),
        knowledge: knowledge.path().to_path_buf(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, state_dir.path(), Duration::ZERO).unwrap();
    let grant_key = [42u8; 32];
    let store = std::sync::Arc::new(
        FsArtifactStore::open(&state_dir.path().join("artifacts"), 10 << 20, grant_key).unwrap(),
    );
    publish_private_artifact(
        &store,
        "secret-report",
        &format!("<!doctype html><h1>{ARTIFACT_CANARY}</h1>"),
    );

    let state = AppState::new(sources, "secret-hub", Vec::new(), Some(writer))
        .with_artifacts(store, crate::ArtifactConfig::default());
    let app = router(state, Access::passkey_only());

    // 1. `/a/~bogus/<slug>/...` WITHOUT fetch-metadata headers MUST fail closed (403)
    //    and never leak the private artifact.
    for path in [
        "/a/~bogus/secret-report/",
        "/a/~bogus/secret-report/index.html",
    ] {
        let res = app
            .clone()
            .oneshot(
                Request::get(path)
                    .header(header::HOST, "hub.example.test")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::FORBIDDEN, "{path}");
        let bytes = axum::body::to_bytes(res.into_body(), 1024 * 1024)
            .await
            .unwrap();
        assert!(!String::from_utf8_lossy(&bytes).contains(ARTIFACT_CANARY));
    }

    // 2. `/a/~bogus/<slug>/index.html` WITH `Sec-Fetch-Site: none; Sec-Fetch-Dest: document`
    //    MUST fail closed (403) and NEVER mint a grant redirect.
    let res = app
        .clone()
        .oneshot(
            Request::get("/a/~bogus/secret-report/index.html")
                .header(header::HOST, "hub.example.test")
                .header("sec-fetch-site", "none")
                .header("sec-fetch-dest", "document")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::FORBIDDEN);
    assert!(res.headers().get(header::LOCATION).is_none());

    // 3. `/a/<slug>/` without `~` redirects to `/signin` when unauthenticated.
    let res = app
        .clone()
        .oneshot(
            Request::get("/a/secret-report/")
                .header(header::HOST, "hub.example.test")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);

    // 4. A genuinely signed HMAC preview grant serves sandbox subresources cleanly (200).
    let grant = crate::artifacts::share::make_preview_grant(
        &grant_key,
        "secret-report",
        crate::clients::now(),
    );
    let res = app
        .oneshot(
            Request::get(format!("/a/~{grant}/secret-report/"))
                .header(header::HOST, "hub.example.test")
                .header(header::ORIGIN, "null")
                .header("sec-fetch-site", "cross-site")
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    let bytes = axum::body::to_bytes(res.into_body(), 1024 * 1024)
        .await
        .unwrap();
    assert!(String::from_utf8_lossy(&bytes).contains(ARTIFACT_CANARY));
}

#[tokio::test]
async fn unauthenticated_auth_and_setup_endpoints_enforce_rate_limits() {
    let hub = PasskeyHub::new(Duration::ZERO);

    // Exhaust GET /setup/{token} bucket.
    for _ in 0..crate::auth::LIMIT_SETUP_LINK {
        let (status, _, _) = hub
            .send(
                Request::get("/setup/not-a-valid-token")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::NOT_FOUND);
    }
    let (status, headers, _) = hub
        .send(
            Request::get("/setup/not-a-valid-token")
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::TOO_MANY_REQUESTS);
    assert_eq!(
        headers
            .get(header::RETRY_AFTER)
            .and_then(|v| v.to_str().ok()),
        Some("60")
    );

    // Exhaust POST /auth/signin/start bucket.
    for _ in 0..crate::auth::LIMIT_SIGNIN_START {
        let (status, _, _) = hub
            .send(
                Request::post("/auth/signin/start")
                    .header(header::ORIGIN, ORIGIN)
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"next":"/"}"#))
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }
    let (status, _, _) = hub
        .send(
            Request::post("/auth/signin/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"next":"/"}"#))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::TOO_MANY_REQUESTS);

    // Exhaust unauthenticated POST /auth/enrol/start bucket.
    for _ in 0..crate::auth::LIMIT_ENROL_START {
        let (status, _, _) = hub
            .send(
                Request::post("/auth/enrol/start")
                    .header(header::ORIGIN, ORIGIN)
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(r#"{"name":"x","token":"","grant":""}"#))
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }
    let (status, _, _) = hub
        .send(
            Request::post("/auth/enrol/start")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(r#"{"name":"x","token":"","grant":""}"#))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::TOO_MANY_REQUESTS);
}

#[tokio::test]
async fn unauthenticated_board_routes_fail_closed_and_leak_zero_preview_content() {
    use mixtape_core::board::{
        BOARD_SCHEMA_VERSION, BlockerKind, BoardNeedItem, BoardPreviewRef, MachineBoardReport,
        PreviewKind,
    };

    const BOARD_CANARY: &str = "SECRET-BOARD-PREVIEW-CANARY-665544";

    let hub = PasskeyHub::new(Duration::ZERO);
    let board = hub.state.board.as_ref().expect("writable hub has board");
    let preview_html = format!("<!doctype html><h1>{BOARD_CANARY}</h1>");
    let report = MachineBoardReport {
        schema_version: BOARD_SCHEMA_VERSION,
        machine_id: "laptop".into(),
        machine_name: "laptop".into(),
        collected_at: 1_700_000_000,
        remote_actions_enabled: true,
        waiting_on_you: vec![BoardNeedItem {
            id: "n-secret".into(),
            machine_id: "laptop".into(),
            machine_name: "laptop".into(),
            project_title: "secret-proj".into(),
            thread_id: "thread-1".into(),
            environment_id: None,
            headline: BOARD_CANARY.into(),
            context_snippet: String::new(),
            kind: BlockerKind::AssistantQuestion,
            choices: Vec::new(),
            can_reply_via_cli: true,
            workflow_run_id: None,
            workflow_wait_name: None,
            previews: vec![BoardPreviewRef {
                attachment_id: "att_secret".into(),
                kind: PreviewKind::HtmlRender,
                title: "Secret preview".into(),
                mime_type: Some("text/html".into()),
                height: Some(200),
                sha256: None,
                size_bytes: Some(preview_html.len() as u64),
            }],
            updated_at: "1m ago".into(),
            source_priority: 20,
        }],
        ..MachineBoardReport::default()
    };
    board.ingest_report(report, 1_700_000_000, true).unwrap();
    board
        .store_preview("laptop", "att_secret.html", preview_html.as_bytes())
        .unwrap();

    for path in ["/board", "/board/preview/laptop/att_secret.html"] {
        let (status, headers, body) = hub
            .send(Request::get(path).body(Body::empty()).unwrap())
            .await;
        assert_eq!(
            status,
            StatusCode::SEE_OTHER,
            "{path} must redirect to /signin when unauthenticated"
        );
        assert!(
            headers
                .get(header::LOCATION)
                .and_then(|v| v.to_str().ok())
                .is_some_and(|l| l.starts_with("/signin?next=")),
            "{path} redirected unexpectedly"
        );
        assert!(
            !body.contains(BOARD_CANARY),
            "{path} leaked board canary when unauthenticated"
        );
    }

    let (status, _, body) = hub
        .send(
            Request::post("/board/action")
                .header(header::ORIGIN, ORIGIN)
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(
                    "csrf=bogus&machine=laptop&action_type=reply_thread&thread_id=thread-1&message=hi",
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(
        status,
        StatusCode::UNAUTHORIZED,
        "POST /board/action must fail closed with 401: {body}"
    );
    assert!(!body.contains(BOARD_CANARY));
}
