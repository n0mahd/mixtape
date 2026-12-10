//! Local HTTP vs HTTPS cookie and HSTS behavior during standalone passkey ceremonies.

use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_fs::Sources;
use tower::ServiceExt;

use crate::AppState;
use crate::test_passkey::{Authenticator, Kind};

async fn run_passkey_req(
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

fn make_passkey_only_hub(
    origin: &str,
) -> (tempfile::TempDir, tempfile::TempDir, AppState, axum::Router) {
    let knowledge = crate::test_repo::repo(&[("AGENTS.md", "# Rules\n")]);
    let state_dir = tempfile::tempdir().unwrap();
    let sources = Sources {
        home: state_dir.path().to_path_buf(),
        knowledge: knowledge.path().to_path_buf(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = crate::edit::Writer::open(origin, state_dir.path(), Duration::ZERO).unwrap();
    let state = AppState::new(sources, "local-hub", Vec::new(), Some(writer));
    let app = crate::router(state.clone(), crate::Access::passkey_only());
    (knowledge, state_dir, state, app)
}

async fn enrol_setup_passkey(
    app: &axum::Router,
    origin: &str,
    state_dir: &std::path::Path,
    key: &mut Authenticator,
) -> String {
    let setup_tok = mixtape_signer::setup::issue(state_dir, Duration::from_mins(15)).unwrap();
    let (status, _, start_body) = run_passkey_req(
        app,
        Request::post("/auth/enrol/start")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(
                serde_json::json!({ "name": "Test key", "token": setup_tok, "grant": "" })
                    .to_string(),
            ))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{start_body}");
    let started: serde_json::Value = serde_json::from_str(&start_body).unwrap();
    let cred = key.register(&started["options"]);
    let (status, headers, finish_body) = run_passkey_req(
        app,
        Request::post("/auth/enrol/finish")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(
                serde_json::json!({
                    "flow": started["flow"].as_str().unwrap(),
                    "credential": cred
                })
                .to_string(),
            ))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{finish_body}");
    headers
        .get(header::SET_COOKIE)
        .and_then(|v| v.to_str().ok())
        .expect("enrol_finish sets cookie")
        .to_owned()
}

#[tokio::test]
async fn local_http_passkey_ceremonies_use_non_secure_cookie_and_omit_hsts() {
    let origin = "http://localhost:7443";
    let (_k, state_dir, state, app) = make_passkey_only_hub(origin);

    // Unauthenticated GET / redirects to /signin?next=/ and omits HSTS.
    let (status, headers, _) =
        run_passkey_req(&app, Request::get("/").body(Body::empty()).unwrap()).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
        Some("/signin?next=/")
    );
    assert!(headers.get(header::STRICT_TRANSPORT_SECURITY).is_none());

    // Enrolment emits `mixtape=...; HttpOnly; SameSite=Strict` (NO Secure, NO __Host-).
    let mut key = Authenticator::new(11, Kind::Es256, origin);
    let set_cookie = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;
    assert!(set_cookie.starts_with("mixtape="), "{set_cookie}");
    assert!(!set_cookie.contains("__Host-"), "{set_cookie}");
    assert!(!set_cookie.contains("Secure"), "{set_cookie}");
    assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
    assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
    let id = set_cookie
        .strip_prefix("mixtape=")
        .unwrap()
        .split(';')
        .next()
        .unwrap()
        .to_owned();
    let cookie_hdr = format!("mixtape={id}");

    // Valid `mixtape=` loads GET / 200 OK; `__Host-mixtape=` is rejected.
    let (status, headers, _) = run_passkey_req(
        &app,
        Request::get("/")
            .header(header::COOKIE, &cookie_hdr)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(headers.get(header::STRICT_TRANSPORT_SECURITY).is_none());
    let (status, _, _) = run_passkey_req(
        &app,
        Request::get("/")
            .header(header::COOKIE, format!("__Host-mixtape={id}"))
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    // Authenticated POST and sign-out work with `mixtape=`.
    let mut ch = HeaderMap::new();
    ch.insert(header::COOKIE, cookie_hdr.parse().unwrap());
    let csrf = state
        .writer
        .as_ref()
        .unwrap()
        .auth
        .session(&ch)
        .unwrap()
        .csrf;
    let (status, headers, _) = run_passkey_req(
        &app,
        Request::post("/settings")
            .header(header::COOKIE, &cookie_hdr)
            .header(header::ORIGIN, origin)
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

    let (status, headers, _) = run_passkey_req(
        &app,
        Request::post("/auth/signout")
            .header(header::COOKIE, &cookie_hdr)
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .body(Body::from(format!("csrf={csrf}")))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers
            .get(header::SET_COOKIE)
            .and_then(|v| v.to_str().ok()),
        Some("mixtape=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0")
    );
}

#[tokio::test]
async fn local_http_signin_and_app_handoff_emit_non_secure_cookie() {
    let origin = "http://localhost:7443";
    let (_k, state_dir, state, app) = make_passkey_only_hub(origin);
    let mut key = Authenticator::new(13, Kind::Es256, origin);
    let _ = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;

    let (status, _, start_body) = run_passkey_req(
        &app,
        Request::post("/auth/signin/start")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(r#"{"next":"/"}"#))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{start_body}");
    let started: serde_json::Value = serde_json::from_str(&start_body).unwrap();
    let finish_payload = serde_json::json!({
        "flow": started["flow"].as_str().unwrap(),
        "credential": key.assert(&started["options"]),
    });
    let (status, headers, finish_body) = run_passkey_req(
        &app,
        Request::post("/auth/signin/finish")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(finish_payload.to_string()))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{finish_body}");
    let signin_cookie = headers[header::SET_COOKIE].to_str().unwrap();
    assert!(signin_cookie.starts_with("mixtape="), "{signin_cookie}");
    assert!(!signin_cookie.contains("__Host-"), "{signin_cookie}");
    assert!(!signin_cookie.contains("Secure"), "{signin_cookie}");
    let pair = signin_cookie.split(';').next().unwrap();
    let (status, _, _) = run_passkey_req(
        &app,
        Request::get("/")
            .header(header::COOKIE, pair)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK);

    // Desktop app hand-off poll emits `mixtape=` without `Secure` too.
    let (status, _, app_start_body) = run_passkey_req(
        &app,
        Request::post("/auth/app/start")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(r#"{"next":"/"}"#))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{app_start_body}");
    let app_started: serde_json::Value = serde_json::from_str(&app_start_body).unwrap();
    let approve_id = app_started["approve"]
        .as_str()
        .unwrap()
        .rsplit('/')
        .next()
        .unwrap();
    let mut fh = HeaderMap::new();
    fh.insert(header::COOKIE, pair.parse().unwrap());
    let w = state.writer.as_ref().unwrap();
    let (sess_key, sess) = w.auth.session_with_key(&fh).unwrap();
    let grant = w.auth.grant(&sess_key, &format!("app_signin:{approve_id}"));
    let (status, _, body) = run_passkey_req(
        &app,
        Request::post(format!("/auth/app/approve/{approve_id}"))
            .header(header::COOKIE, pair)
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .body(Body::from(format!("csrf={}&grant={grant}", sess.csrf)))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let poll_payload = serde_json::json!({ "poll": app_started["poll"].as_str().unwrap() });
    let (status, headers, poll_body) = run_passkey_req(
        &app,
        Request::post("/auth/app/poll")
            .header(header::ORIGIN, origin)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(poll_payload.to_string()))
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{poll_body}");
    let poll_cookie = headers[header::SET_COOKIE].to_str().unwrap();
    assert!(poll_cookie.starts_with("mixtape="), "{poll_cookie}");
    assert!(!poll_cookie.contains("__Host-"), "{poll_cookie}");
    assert!(!poll_cookie.contains("Secure"), "{poll_cookie}");
}

#[tokio::test]
async fn https_passkey_ceremony_emits_host_secure_cookie_hsts_and_rejects_plain_cookie() {
    let origin = "https://hub.test";
    let (_k, state_dir, _state, app) = make_passkey_only_hub(origin);
    let mut key = Authenticator::new(12, Kind::Es256, origin);
    let set_cookie = enrol_setup_passkey(&app, origin, state_dir.path(), &mut key).await;
    assert!(set_cookie.starts_with("__Host-mixtape="), "{set_cookie}");
    assert!(set_cookie.contains("Secure"), "{set_cookie}");
    assert!(set_cookie.contains("HttpOnly"), "{set_cookie}");
    assert!(set_cookie.contains("SameSite=Strict"), "{set_cookie}");
    let id = set_cookie
        .strip_prefix("__Host-mixtape=")
        .unwrap()
        .split(';')
        .next()
        .unwrap();

    let (status, headers, _) = run_passkey_req(
        &app,
        Request::get("/")
            .header(header::COOKIE, format!("__Host-mixtape={id}"))
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(
        headers
            .get(header::STRICT_TRANSPORT_SECURITY)
            .and_then(|v| v.to_str().ok()),
        Some("max-age=31536000")
    );

    let (status, _, _) = run_passkey_req(
        &app,
        Request::get("/")
            .header(header::COOKIE, format!("mixtape={id}"))
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::SEE_OTHER,
        "https hub must reject insecure mixtape= cookie"
    );
}
