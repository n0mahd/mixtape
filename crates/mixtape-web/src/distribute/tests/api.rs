use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use sha2::{Digest, Sha256};
use tower::ServiceExt as _;

use super::{
    LOGIN, ORIGIN, SendHub, admin_req, call, fresh_code, mint_cli_token, pair_request, pairing_hub,
    post_form,
};
use crate::distribute::decode_b64;

#[tokio::test]
async fn a_machine_pairs_once_and_reports() {
    let (_tmp, state, app) = pairing_hub();
    let json = |path: &str, body: String, token: Option<&str>| {
        crate::test_repo::bearer_json("POST", path, token, Some(body))
    };
    let code =
        mixtape_signer::setup::issue_pairing(&state, std::time::Duration::from_mins(15)).unwrap();
    let wrong = format!(
        r#"{{"code":"{code}","hub":"https://elsewhere.test","machine":"laptop","user":"me"}}"#
    );
    let (status, body) = call(&app, json("/api/pair", wrong, None)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(body.contains("https://hub.test"), "names the right address");
    let pair =
        format!(r#"{{"code":"{code}","hub":"https://hub.test/","machine":"laptop","user":"me"}}"#);
    let (status, body) = call(&app, json("/api/pair", pair.clone(), None)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let resp: mixtape_core::distribution::PairResponse = serde_json::from_str(&body).unwrap();
    assert_eq!(resp.hub, "https://hub.test");
    let (status, _) = call(&app, json("/api/pair", pair, None)).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "a code works once");

    let get = |token: &str| {
        Request::get("/api/release")
            .header("tailscale-user-login", "owner@github")
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .body(Body::empty())
            .unwrap()
    };
    assert_eq!(
        call(&app, get(&resp.token)).await.0,
        StatusCode::NO_CONTENT,
        "no release yet"
    );
    assert_eq!(
        call(&app, get(&"0".repeat(64))).await.0,
        StatusCode::UNAUTHORIZED
    );

    let page = || {
        Request::get("/machines")
            .header("tailscale-user-login", "owner@github")
            .body(Body::empty())
            .unwrap()
    };
    let (_, html) = call(&app, page()).await;
    assert!(
        html.contains("2 machines · 1 reporting"),
        "paired but silent isn't reporting: {html}"
    );

    let report = r#"{"release":null,"at":0,"harnesses":[{"kind":"codex","present":true,"skills_from_mixtape":3,"skills_outside":1,"broken":0,"instructions":"linked","hooks_managed":0}],"problems":["one thing failed"]}"#;
    assert_eq!(
        call(&app, json("/api/report", report.into(), Some(&resp.token)))
            .await
            .0,
        StatusCode::NO_CONTENT
    );
    let (_, html) = call(&app, page()).await;
    assert!(html.contains("2 machines · 2 reporting"), "{html}");
    assert!(
        html.contains("3 skills from Mixtape") && html.contains("One thing failed"),
        "{html}"
    );
    assert!(!html.contains("local edit"), "{html}");

    // Edits mxtp kept from its copies show in one line on the machine's row.
    let kept = r#"{"original":"~/.local/share/mixtape/sources/knowledge/skills/a/SKILL.md","copy":"~/.local/state/mixtape-client/replaced/2026-11-28/.local/share/mixtape/sources/knowledge/skills/a/SKILL.md"}"#;
    let report = format!(
        r#"{{"release":null,"at":1,"harnesses":[],"problems":[],"kept_edits":[{kept},{kept}]}}"#
    );
    let (status, _) = call(&app, json("/api/report", report, Some(&resp.token))).await;
    assert_eq!(status, StatusCode::NO_CONTENT);
    let (_, html) = call(&app, page()).await;
    assert!(html.contains("Kept 2 local edits"), "{html}");
    assert!(
        html.contains("In ~/.local/state/mixtape-client/replaced. Make the change in Mixtape"),
        "{html}"
    );
}

/// Each paired machine's mxtp, from its requests' user agent (older builds too)
/// and its report: shown in muted words on Machines and kept in `clients.json`.
#[tokio::test]
async fn the_hub_keeps_which_mxtp_each_machine_runs() {
    let (_tmp, state, app) = pairing_hub();
    let (status, body) = call(&app, pair_request(&fresh_code(&state))).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let resp: mixtape_core::distribution::PairResponse = serde_json::from_str(&body).unwrap();
    let request = |r: axum::http::request::Builder, ua: &str| {
        r.header("tailscale-user-login", "owner@github")
            .header(header::AUTHORIZATION, format!("Bearer {}", resp.token))
            .header(header::USER_AGENT, ua)
    };
    let page = || {
        Request::get("/machines")
            .header("tailscale-user-login", "owner@github")
            .body(Body::empty())
            .unwrap()
    };
    let get = |ua: &str| {
        request(Request::get("/api/release"), ua)
            .body(Body::empty())
            .unwrap()
    };
    assert_eq!(call(&app, get("curl/8")).await.0, StatusCode::NO_CONTENT);
    let (_, html) = call(&app, page()).await;
    assert!(
        html.contains(r#"<span class="row-desc muted client-version">mxtp (older build)</span>"#),
        "a build that never named itself is an older one: {html}"
    );

    // An older mxtp names its build only in its user agent.
    assert_eq!(
        call(&app, get("mxtp/0.0.9")).await.0,
        StatusCode::NO_CONTENT
    );
    let (_, html) = call(&app, page()).await;
    assert!(html.contains(">mxtp 0.0.9 (older)</span>"), "{html}");

    // A current one says its protocol in its report too, and stops counting as older.
    let report = r#"{"release":null,"at":2,"harnesses":[],"problems":[],"protocol_version":2,"client_version":"0.1.0"}"#;
    let post = request(Request::post("/api/report"), "mxtp/0.1.0")
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(report))
        .unwrap();
    assert_eq!(call(&app, post).await.0, StatusCode::NO_CONTENT);
    let (_, html) = call(&app, page()).await;
    assert!(html.contains(">mxtp 0.1.0</span>"), "{html}");
    let saved: serde_json::Value =
        serde_json::from_slice(&std::fs::read(state.join("clients.json")).unwrap()).unwrap();
    assert_eq!(saved[0]["client_version"], "0.1.0");
    assert_eq!(saved[0]["protocol_version"], 2);
}

/// Settings shows when each CLI token was last used; using one records it at most
/// once a minute.
#[tokio::test]
async fn a_cli_token_records_its_last_use_at_most_once_a_minute() {
    let hub = SendHub::new();
    let token = mint_cli_token(&hub, "desk");
    let file = hub.home.join("state/cli-tokens.json");
    let set_last_used = |secs: u64| {
        let mut list: serde_json::Value =
            serde_json::from_str(&std::fs::read_to_string(&file).unwrap()).unwrap();
        list[0]["last_used"] = secs.into();
        std::fs::write(&file, list.to_string()).unwrap();
    };
    let last_used = || -> u64 {
        let list: serde_json::Value =
            serde_json::from_str(&std::fs::read_to_string(&file).unwrap()).unwrap();
        list[0]["last_used"].as_u64().unwrap()
    };
    let use_it = || {
        admin_req(Request::get("/api/admin/machines"), &token)
            .body(Body::empty())
            .unwrap()
    };
    let now = crate::clients::now();

    set_last_used(now - 30);
    assert_eq!(call(&hub.app, use_it()).await.0, StatusCode::OK);
    assert_eq!(
        last_used(),
        now - 30,
        "used within the minute: not written again"
    );

    set_last_used(1_795_737_600);
    let (_, page) = call(&hub.app, hub.get("/settings")).await;
    assert!(page.contains("last used 2026-11-27"), "{page}");
    assert_eq!(call(&hub.app, use_it()).await.0, StatusCode::OK);
    assert!(last_used() >= now, "an older use is replaced");
    let (_, page) = call(&hub.app, hub.get("/settings")).await;
    assert!(
        page.contains(&format!("last used {}", crate::edit::day(now))),
        "{page}"
    );
}

#[tokio::test]
async fn admin_cli_api_manages_machines_behind_cli_tokens() {
    let hub = SendHub::new();
    let cli_token = mint_cli_token(&hub, "laptop");

    // Missing token is rejected.
    let no_auth = Request::get("/api/admin/machines")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    assert_eq!(call(&hub.app, no_auth).await.0, StatusCode::UNAUTHORIZED);

    // Add tracked machine, list, and issue a pairing code.
    let add_req = admin_req(Request::post("/api/admin/machines"), &cli_token)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(r#"{"name":"workstation"}"#))
        .unwrap();
    assert_eq!(call(&hub.app, add_req).await.0, StatusCode::CREATED);

    let (status, body) = call(
        &hub.app,
        admin_req(Request::get("/api/admin/machines"), &cli_token)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let listed: mixtape_core::distribution::MachinesListResponse =
        serde_json::from_str(&body).unwrap();
    assert_eq!(listed.hub, "hub");
    assert!(listed.machines.iter().any(|m| m.name == "workstation"));

    let (status, body) = call(
        &hub.app,
        admin_req(Request::post("/api/admin/pair-code"), &cli_token)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let issued: mixtape_core::distribution::PairCodeResponse = serde_json::from_str(&body).unwrap();

    // Pair using the issued code; header dropdown reflects paired state, and ordinary client token is refused on admin API.
    let do_pair = Request::post("/api/pair")
        .header("tailscale-user-login", LOGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(format!(
            r#"{{"code":"{}","hub":"{ORIGIN}","machine":"workstation","user":"me"}}"#,
            issued.code
        )))
        .unwrap();
    let (status, body) = call(&hub.app, do_pair).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let paired: mixtape_core::distribution::PairResponse = serde_json::from_str(&body).unwrap();
    let (_, machines_html) = call(&hub.app, hub.get("/machines")).await;
    assert!(machines_html.contains("workstation") && machines_html.contains("Paired"));
    assert_eq!(
        call(
            &hub.app,
            admin_req(Request::get("/api/admin/machines"), &paired.token)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .0,
        StatusCode::UNAUTHORIZED
    );

    // Removing workstation drops both the tracked entry and its paired client; second time is 404.
    let del = || {
        admin_req(
            Request::delete("/api/admin/machines/workstation"),
            &cli_token,
        )
        .body(Body::empty())
        .unwrap()
    };
    let (status, body) = call(&hub.app, del()).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let removed: mixtape_core::distribution::RemoveMachineResponse =
        serde_json::from_str(&body).unwrap();
    assert!(removed.removed_machine);
    assert_eq!(removed.removed_clients, 1);
    assert_eq!(call(&hub.app, del()).await.0, StatusCode::NOT_FOUND);

    // Revoking the CLI token immediately blocks it.
    let tokens = crate::tokens::CliTokens::open(&hub.home.join("state")).list();
    assert_eq!(tokens.len(), 1);
    let (status, _) = call(
        &hub.app,
        post_form(
            &hub,
            &format!("/settings/tokens/{}/remove", tokens[0].id),
            format!("csrf={}", hub.csrf),
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        call(
            &hub.app,
            admin_req(Request::get("/api/admin/machines"), &cli_token)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .0,
        StatusCode::UNAUTHORIZED
    );
}

#[tokio::test]
async fn a_machine_reads_the_update_waiting_for_the_tap_and_nothing_more() {
    let hub = SendHub::new();
    let crate::clients::Paired { token, .. } =
        hub.writer().clients.pair("laptop", "me", None).unwrap();
    let as_machine = |t: &str| {
        Request::get("/api/pending")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {t}"))
            .body(Body::empty())
            .unwrap()
    };
    assert_eq!(
        call(&hub.app, as_machine("nope")).await.0,
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        call(&hub.app, as_machine(&token)).await.0,
        StatusCode::NO_CONTENT
    );

    // The owner opens the check page Local Mixtape links to and builds the update.
    let (status, page) = call(&hub.app, hub.get("/send/check")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("action=\"/send/review\""), "{page}");
    let form = format!("csrf={}&next=%2F%3Fsent%3D1&back=%2F", hub.csrf);
    let res = hub
        .app
        .clone()
        .oneshot(post_form(&hub, "/send/review", form))
        .await
        .unwrap();
    let to = res.headers()[header::LOCATION].to_str().unwrap().to_owned();
    let id = to.trim_start_matches("/send/review/").to_owned();

    let (status, body) = call(&hub.app, as_machine(&token)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    let bytes = hub.pending_bytes(&id);
    assert_eq!(decode_b64(v["manifest"].as_str().unwrap()).unwrap(), bytes);
    let code = mixtape_core::release::check_code(&Sha256::digest(&bytes));
    assert_eq!(v["code"], code.as_str());
    let (_, check) = call(&hub.app, hub.get(&to)).await;
    assert!(check.contains(&format!("Check code {code}")), "{check}");

    // Reading it changed nothing: the update is stored only by the owner's tap.
    assert_eq!(hub.writer().releases.numbers(), Vec::<u64>::new());
    let unsigned = Request::get("/send/check")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let res = hub.app.clone().oneshot(unsigned).await.unwrap();
    assert_eq!(
        res.status(),
        StatusCode::SEE_OTHER,
        "signed out: sign in first"
    );
}
