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
