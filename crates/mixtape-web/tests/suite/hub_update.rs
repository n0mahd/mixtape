//! Integration tests for passkey-gated Hub self-update routes:
//! - `GET /updates/status`
//! - `GET /updates/version`
//! - `POST /updates/check`
//! - `POST /updates/apply`

use std::cell::RefCell;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;

use axum::Router;
use axum::body::Body;
use axum::http::{Method, Request, StatusCode, header};
use axum::routing::get;
use mixtape_web::hub_update::{HubUpdater, ReleaseSource, this_target};
use mixtape_web::ui_events::UiEvents;
use mixtape_web::{Access, router};
use serde_json::json;
use tokio::net::TcpListener;

use crate::common::{TestHub, bearer_req, send, sha256_hex};

fn make_script(body: &str) -> Vec<u8> {
    format!("#!/bin/sh\n{body}\n").into_bytes()
}

async fn spawn_mock_release_server(
    host: &str,
    host_bin: Vec<u8>,
) -> (String, tokio::task::JoinHandle<()>) {
    let sums = format!("{}  mxtp-{host}\n", sha256_hex(&host_bin));
    let app = Router::new()
        .route(
            "/releases/latest",
            get(|| async {
                (
                    StatusCode::FOUND,
                    [(header::LOCATION, "/releases/tag/v0.1.5")],
                )
            }),
        )
        .route(
            "/releases/download/v0.1.5/SHA256SUMS",
            get(move || {
                let s = sums.clone();
                async move { s }
            }),
        )
        .route(
            &format!("/releases/download/v0.1.5/mxtp-{host}"),
            get(move || {
                let b = host_bin.clone();
                async move { b }
            }),
        );
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (format!("http://{addr}"), handle)
}

struct UpdateFixture {
    hub: TestHub,
    host: &'static str,
    fake_exe: PathBuf,
    original_bin: Vec<u8>,
    new_bin: Vec<u8>,
    valid_grant: String,
    second_valid_grant: String,
    wrong_grant: String,
    cli_token: String,
    restart_rx: tokio::sync::watch::Receiver<Option<PathBuf>>,
    server: tokio::task::JoinHandle<()>,
}

impl UpdateFixture {
    async fn new() -> Self {
        let host = this_target().unwrap();
        let new_bin = make_script("echo 'mxtp 0.1.5'");
        let (mock_base, server) = spawn_mock_release_server(host, new_bin.clone()).await;

        let grant_cell = RefCell::new(String::new());
        let second_grant_cell = RefCell::new(String::new());
        let wrong_cell = RefCell::new(String::new());
        let cli_cell = RefCell::new(String::new());

        let (restart_tx, restart_rx) = tokio::sync::watch::channel(None::<PathBuf>);
        let builder = TestHub::builder().applied_update();
        let state_dir = builder.state_dir().to_path_buf();
        let fake_exe = builder.home().join("bin/mxtp");
        fs::create_dir_all(fake_exe.parent().unwrap()).unwrap();
        let original_bin = make_script("echo 'mxtp 0.1.4'");
        fs::write(&fake_exe, &original_bin).unwrap();
        fs::set_permissions(&fake_exe, fs::Permissions::from_mode(0o755)).unwrap();

        let updater = Arc::new(HubUpdater::for_testing(
            "0.1.4",
            Some(host),
            Some(state_dir),
            Some(fake_exe.clone()),
            ReleaseSource::parse_override(&mock_base, true).unwrap(),
            UiEvents::new(),
        ));
        let hub = builder.build_with(
            |w, cookie| {
                *grant_cell.borrow_mut() = w.test_grant(cookie, "hub_update");
                *second_grant_cell.borrow_mut() = w.test_grant(cookie, "hub_update");
                *wrong_cell.borrow_mut() = w.test_grant(cookie, "create_token");
                let (_, raw_cli) = w.tokens.create("workstation").unwrap();
                *cli_cell.borrow_mut() = raw_cli;
            },
            |s| {
                s.with_hub_updater(Arc::clone(&updater))
                    .with_restart_sender(restart_tx)
            },
        );

        Self {
            hub,
            host,
            fake_exe,
            original_bin,
            new_bin,
            valid_grant: grant_cell.into_inner(),
            second_valid_grant: second_grant_cell.into_inner(),
            wrong_grant: wrong_cell.into_inner(),
            cli_token: cli_cell.into_inner(),
            restart_rx,
            server,
        }
    }

    fn post_json(&self, path: &str, body: String) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", &self.hub.login)
            .header(header::ORIGIN, &self.hub.origin)
            .header(header::COOKIE, &self.hub.cookie)
            .header("x-mixtape-csrf", &self.hub.csrf)
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(body))
            .unwrap()
    }
}

impl Drop for UpdateFixture {
    fn drop(&mut self) {
        self.server.abort();
    }
}

#[tokio::test]
async fn updates_get_and_check_enforce_owner_session_and_reject_cli_and_mcp_tokens() {
    let f = UpdateFixture::new().await;

    // Unauthenticated GET fails closed with 401 in both Tailscale and PasskeyOnly modes.
    assert_eq!(
        f.hub.get_as("/updates/status", false).await.status,
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        f.hub.get_as("/updates/version", false).await.status,
        StatusCode::UNAUTHORIZED
    );
    let pk_app = router(f.hub.state.clone(), Access::passkey_only());
    for path in ["/updates/status", "/updates/version"] {
        let res = send(&pk_app, Request::get(path).body(Body::empty()).unwrap()).await;
        assert_eq!(res.status, StatusCode::UNAUTHORIZED, "{path}");
    }

    // CLI bearer token and MCP/gateway bearer token are rejected on GET and POST.
    let fake_mcp_token = "atg_00000000000000000000000000000000";
    for token in [f.cli_token.as_str(), fake_mcp_token] {
        let r_get = send(
            &f.hub.app,
            bearer_req(
                Method::GET,
                "/updates/status",
                Some(token),
                None,
                Vec::new(),
            ),
        )
        .await;
        assert_eq!(r_get.status, StatusCode::UNAUTHORIZED);

        let r_apply = send(
            &f.hub.app,
            bearer_req(
                Method::POST,
                "/updates/apply",
                Some(token),
                Some("application/json"),
                json!({ "grant": f.valid_grant }).to_string().into_bytes(),
            ),
        )
        .await;
        assert_eq!(r_apply.status, StatusCode::FORBIDDEN);
    }

    // Signed-in owner reads version, status, and triggers on-demand check with CSRF.
    let ver = f.hub.get("/updates/version").await;
    assert_eq!(ver.status, StatusCode::OK, "{}", ver.text());
    assert_eq!(ver.json(), json!({ "version": "0.1.4" }));

    let status = f.hub.get("/updates/status").await;
    assert_eq!(status.status, StatusCode::OK, "{}", status.text());
    let sj = status.json();
    assert_eq!(sj["state"], "idle");
    assert_eq!(sj["current_version"], "0.1.4");
    assert_eq!(sj["can_self_update_hub"], true);
    assert_eq!(sj["can_stage_clients"], true);
    assert_eq!(sj["builds_waiting"], 0);

    let no_csrf = f
        .hub
        .send(
            Request::post("/updates/check")
                .header("tailscale-user-login", &f.hub.login)
                .header(header::ORIGIN, &f.hub.origin)
                .header(header::COOKIE, &f.hub.cookie)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(no_csrf.status, StatusCode::FORBIDDEN);

    let check = f
        .hub
        .send(
            Request::post("/updates/check")
                .header("tailscale-user-login", &f.hub.login)
                .header(header::ORIGIN, &f.hub.origin)
                .header(header::COOKIE, &f.hub.cookie)
                .header("x-mixtape-csrf", &f.hub.csrf)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(check.status, StatusCode::OK, "{}", check.text());
    let cj = check.json();
    assert_eq!(cj["state"], "available");
    assert_eq!(cj["latest_version"], "0.1.5");
}

#[tokio::test]
async fn updates_apply_requires_fresh_hub_update_grant_stages_dist_and_triggers_restart() {
    let mut f = UpdateFixture::new().await;

    // `hub_update` always requires a fresh passkey tap (never satisfied by verification window).
    let confirm = f
        .hub
        .send(f.post_json(
            "/auth/confirm/start",
            json!({ "action": "hub_update" }).to_string(),
        ))
        .await;
    assert_eq!(confirm.status, StatusCode::FORBIDDEN);
    assert!(
        confirm.json().get("grant").is_none(),
        "hub_update must require a fresh passkey tap"
    );

    // Missing, bogus, or wrong-action grants are rejected without touching disk.
    for body in [
        json!({}).to_string(),
        json!({ "grant": "bogus-grant" }).to_string(),
        json!({ "grant": f.wrong_grant }).to_string(),
    ] {
        let r = f.hub.send(f.post_json("/updates/apply", body)).await;
        assert_eq!(r.status, StatusCode::FORBIDDEN, "{}", r.text());
    }
    assert_eq!(fs::read(&f.fake_exe).unwrap(), f.original_bin);

    // Valid single-use `hub_update` grant succeeds, stages `dist/`, swaps exe, and schedules restart.
    let apply = f
        .hub
        .send(f.post_json(
            "/updates/apply",
            json!({ "grant": f.valid_grant }).to_string(),
        ))
        .await;
    assert_eq!(apply.status, StatusCode::OK, "{}", apply.text());
    let aj = apply.json();
    assert_eq!(aj["ok"], true);
    assert_eq!(aj["restarting"], true);
    assert_eq!(aj["target_version"], "0.1.5");
    assert_eq!(aj["staged_targets"], json!([f.host]));
    assert_eq!(aj["builds_waiting"], 1);
    assert!(aj["hub_managed_reason"].is_null());

    // Single-use grant replay is rejected.
    let replay = f
        .hub
        .send(f.post_json(
            "/updates/apply",
            json!({ "grant": f.valid_grant }).to_string(),
        ))
        .await;
    assert_eq!(replay.status, StatusCode::FORBIDDEN);

    // Second apply with a brand-new valid grant while `Restarting` returns 409 Conflict.
    let busy = f
        .hub
        .send(f.post_json(
            "/updates/apply",
            json!({ "grant": f.second_valid_grant }).to_string(),
        ))
        .await;
    assert_eq!(busy.status, StatusCode::CONFLICT, "{}", busy.text());

    // On-demand `POST /updates/check` while `Restarting` preserves `restarting` state.
    let check_while_restarting = f
        .hub
        .send(
            Request::post("/updates/check")
                .header("tailscale-user-login", &f.hub.login)
                .header(header::ORIGIN, &f.hub.origin)
                .header(header::COOKIE, &f.hub.cookie)
                .header("x-mixtape-csrf", &f.hub.csrf)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(
        check_while_restarting.status,
        StatusCode::OK,
        "{}",
        check_while_restarting.text()
    );
    assert_eq!(check_while_restarting.json()["state"], "restarting");

    // Restart watch channel fires with the updated executable path after the flush delay.
    tokio::time::timeout(
        Duration::from_secs(2),
        f.restart_rx.wait_for(Option::is_some),
    )
    .await
    .expect("restart channel fired")
    .unwrap();
    assert_eq!(f.restart_rx.borrow().as_deref(), Some(f.fake_exe.as_path()));
    assert_eq!(fs::read(&f.fake_exe).unwrap(), f.new_bin);
    assert_eq!(
        fs::read(
            f.hub
                .state_dir
                .join("dist")
                .join(format!("mxtp-{}", f.host))
        )
        .unwrap(),
        f.new_bin
    );
}

fn enrol_test_passkey(state_dir: &std::path::Path) {
    use p256::ecdsa::SigningKey;

    let signing_key = SigningKey::from_slice(&[7_u8; 32]).unwrap();
    let point = signing_key.verifying_key().to_sec1_point(false);
    let raw = point.as_bytes();
    let b64 = mixtape_signer::b64url;
    let cred_id = b"hub-update-passkey-1";
    let passkey = format!(
        r#"{{"cred":{{"cred_id":"{}","cred":{{"type_":"ES256","key":{{"EC_EC2":{{"curve":"SECP256R1","x":"{}","y":"{}"}}}}}},"counter":0,"transports":null,"user_verified":true,"backup_eligible":false,"backup_state":false,"registration_policy":"required","extensions":{{"cred_protect":"NotRequested","hmac_create_secret":"NotRequested","appid":"NotRequested","cred_props":"NotRequested"}},"attestation":{{"data":"None","metadata":"None"}},"attestation_format":"none"}}}}"#,
        b64(cred_id),
        b64(&raw[1..33]),
        b64(&raw[33..65])
    );
    let store = format!(
        r#"{{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{{"name":"Laptop","added":0,"last_used":null,"passkey":{passkey}}}]}}"#
    );
    fs::create_dir_all(state_dir).unwrap();
    fs::write(state_dir.join("passkeys.json"), store).unwrap();
}

fn verified_hub_with_passkey() -> TestHub {
    let builder = TestHub::builder().applied_update();
    enrol_test_passkey(builder.state_dir());
    builder.build_with(
        |w, cookie| {
            let mut h = axum::http::HeaderMap::new();
            h.insert(header::COOKIE, cookie.parse().unwrap());
            let session_key = w.auth.session_key(&h).expect("test session key");
            w.auth.mark_verified(&session_key);
            assert!(
                w.auth.is_verified(&session_key),
                "session must be actively verified for this test"
            );
            assert!(w.signer.has_keys(), "test passkey must be enrolled");
        },
        |s| s,
    )
}

fn owner_post_json(hub: &TestHub, path: &str, body: &serde_json::Value) -> Request<Body> {
    Request::post(path)
        .header("tailscale-user-login", &hub.login)
        .header(header::ORIGIN, &hub.origin)
        .header(header::COOKIE, &hub.cookie)
        .header("x-mixtape-csrf", &hub.csrf)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(body.to_string()))
        .unwrap()
}

#[tokio::test]
async fn hub_update_confirm_and_app_handoff_require_fresh_passkey_tap_even_when_session_verified() {
    let hub = verified_hub_with_passkey();

    // Sanity check: an ordinary sensitive action on the verified session shortcuts to a grant.
    let cached = hub
        .send(owner_post_json(
            &hub,
            "/auth/app/confirm/start",
            &json!({ "action": "create_token" }),
        ))
        .await;
    assert_eq!(cached.status, StatusCode::OK, "{}", cached.text());
    assert!(
        cached.json()["grant"].as_str().is_some(),
        "verified session should still shortcut non-fresh-tap actions"
    );

    // Direct `/auth/confirm/start` for `hub_update` must demand a fresh WebAuthn challenge.
    let direct = hub
        .send(owner_post_json(
            &hub,
            "/auth/confirm/start",
            &json!({ "action": "hub_update" }),
        ))
        .await;
    assert_eq!(direct.status, StatusCode::OK, "{}", direct.text());
    let dj = direct.json();
    assert!(
        dj.get("grant").is_none(),
        "direct hub_update must never shortcut from verified session: {dj}"
    );
    assert!(
        dj["flow"].as_str().is_some(),
        "expected WebAuthn flow: {dj}"
    );
    assert!(
        dj["options"]["publicKey"]["challenge"].as_str().is_some(),
        "expected WebAuthn challenge: {dj}"
    );

    // Desktop/app hand-off `POST /auth/app/confirm/start` for `hub_update` must NOT shortcut-mint
    // a grant even while `is_verified == true`, and must return the Hub update description.
    let handoff = hub
        .send(owner_post_json(
            &hub,
            "/auth/app/confirm/start",
            &json!({ "action": "hub_update" }),
        ))
        .await;
    assert_eq!(handoff.status, StatusCode::OK, "{}", handoff.text());
    let hj = handoff.json();
    assert!(
        hj.get("grant").is_none(),
        "app confirm start for hub_update must never shortcut from verified session: {hj}"
    );
    assert_eq!(hj["summary"], "Confirm updating Mixtape Hub.");
    assert!(hj["poll"].as_str().is_some(), "expected poll secret: {hj}");
    assert!(hj["code"].as_str().is_some(), "expected 6-digit code: {hj}");
    let approve_url = hj["approve"].as_str().expect("approve URL");
    let id = approve_url
        .rsplit_once("/auth/app/confirm/")
        .map(|(_, id)| id)
        .expect("approve URL must end with /auth/app/confirm/<id>");

    // Approving that `app_confirm:<id>` hand-off via `/auth/confirm/start` must ALSO require
    // a fresh WebAuthn passkey tap (never satisfied by the active verification window).
    let approve_start = hub
        .send(owner_post_json(
            &hub,
            "/auth/confirm/start",
            &json!({ "action": format!("app_confirm:{id}") }),
        ))
        .await;
    assert_eq!(
        approve_start.status,
        StatusCode::OK,
        "{}",
        approve_start.text()
    );
    let aj = approve_start.json();
    assert!(
        aj.get("grant").is_none(),
        "app_confirm:<id> for hub_update must never shortcut from verified session: {aj}"
    );
    assert!(
        aj["flow"].as_str().is_some(),
        "expected WebAuthn flow for app_confirm:<id>: {aj}"
    );
    assert!(
        aj["options"]["publicKey"]["challenge"].as_str().is_some(),
        "expected WebAuthn challenge for app_confirm:<id>: {aj}"
    );
}

#[tokio::test]
async fn unknown_or_expired_app_confirm_never_shortcuts_to_grant() {
    let hub = verified_hub_with_passkey();

    // Start a real `app_confirm:<id>` hand-off so we can also test post-eviction rejection.
    let handoff = hub
        .send(owner_post_json(
            &hub,
            "/auth/app/confirm/start",
            &json!({ "action": "hub_update" }),
        ))
        .await;
    assert_eq!(handoff.status, StatusCode::OK, "{}", handoff.text());
    let id = handoff.json()["approve"]
        .as_str()
        .and_then(|url| url.rsplit_once("/auth/app/confirm/"))
        .map(|(_, id)| id.to_owned())
        .expect("approve URL must end with /auth/app/confirm/<id>");

    // Unknown `app_confirm:<id>` must NEVER shortcut to a grant even on an actively verified
    // session, and must be rejected as 400 Bad Request.
    for stale_action in ["app_confirm:does-not-exist", "app_confirm:"] {
        let stale = hub
            .send(owner_post_json(
                &hub,
                "/auth/confirm/start",
                &json!({ "action": stale_action }),
            ))
            .await;
        assert_eq!(
            stale.status,
            StatusCode::BAD_REQUEST,
            "{stale_action}: {}",
            stale.text()
        );
        assert!(
            !stale.text().contains("\"grant\""),
            "{stale_action} must never shortcut to a grant: {}",
            stale.text()
        );
    }

    // Evicting the original hand-off (filling the 16-entry bounded table) while the session
    // stays actively verified also causes `/auth/confirm/start` for the evicted
    // `app_confirm:<id>` to fail closed with 400 and no grant.
    for _ in 0..16 {
        let next = hub
            .send(owner_post_json(
                &hub,
                "/auth/app/confirm/start",
                &json!({ "action": "hub_update" }),
            ))
            .await;
        assert_eq!(next.status, StatusCode::OK, "{}", next.text());
    }
    let expired = hub
        .send(owner_post_json(
            &hub,
            "/auth/confirm/start",
            &json!({ "action": format!("app_confirm:{id}") }),
        ))
        .await;
    assert_eq!(
        expired.status,
        StatusCode::BAD_REQUEST,
        "{}",
        expired.text()
    );
    assert!(
        !expired.text().contains("\"grant\""),
        "evicted/expired app_confirm:<id> must never shortcut to a grant: {}",
        expired.text()
    );
}
