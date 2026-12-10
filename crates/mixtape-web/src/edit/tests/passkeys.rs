//! Passkey enrolment, removal, sign-out, CLI token, and background-sync sign-in tests.

use std::fs;

use axum::http::{StatusCode, header};

use super::{
    Browser, Hub, LOGIN, ORIGIN, add_passkey, call_json, confirm, enrol_finish, enrol_start,
    first_passkey, form_as, get, hub, hub_with, json, options, page_as, send, sign_in_with,
    stored_sessions, with_csrf, writer_keys,
};
use crate::auth::Auth;
use crate::test_passkey::{Authenticator, Kind};

#[tokio::test]
async fn first_run_trusts_the_tailscale_login_while_open() {
    let hub = hub();
    let (status, _, page) = send(&hub, get(&hub, "/signin", false)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(LOGIN) && page.contains("Create passkey"),
        "{page}"
    );
    assert!(!page.contains("setup code"));
    let (status, _, body) = send(
        &hub,
        json("/auth/enrol/start", r#"{"name":"Laptop"}"#, ORIGIN),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains(r#""flow""#) && body.contains("publicKey"));
    let (status, ..) = send(
        &hub,
        json("/auth/enrol/start", r#"{"name":"x"}"#, "https://evil.test"),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn a_closed_first_run_points_to_the_setup_command() {
    let hub = hub_with(std::time::Duration::ZERO);
    let (_, _, page) = send(&hub, get(&hub, "/signin", false)).await;
    assert!(
        page.contains("mxtp hub setup") && !page.contains("Create passkey"),
        "{page}"
    );
    let (status, _, body) = send(&hub, json("/auth/enrol/start", r#"{"name":"x"}"#, ORIGIN)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert!(body.contains("mxtp hub setup"));
}

#[tokio::test]
async fn setup_links_work_once() {
    let hub = hub_with(std::time::Duration::ZERO);
    let token =
        mixtape_signer::setup::issue(&hub.state, std::time::Duration::from_mins(15)).unwrap();
    let (status, _, page) = send(&hub, get(&hub, &format!("/setup/{token}"), false)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains(&format!(r#"name="token" value="{token}""#)));
    let start = format!(r#"{{"name":"Phone","token":"{token}"}}"#);
    let (status, _, body) = send(&hub, json("/auth/enrol/start", &start, ORIGIN)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let (status, ..) = send(
        &hub,
        get(&hub, &format!("/setup/{}", "0".repeat(64)), false),
    )
    .await;
    assert_eq!(status, StatusCode::NOT_FOUND);
    assert!(mixtape_signer::setup::redeem(&hub.state, &token).unwrap());
    let (status, ..) = send(&hub, get(&hub, &format!("/setup/{token}"), false)).await;
    assert_eq!(status, StatusCode::NOT_FOUND, "used up");
    let (status, ..) = send(&hub, json("/auth/enrol/start", &start, ORIGIN)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn adding_a_passkey_asks_for_a_tap_from_an_enrolled_one() {
    let hub = hub();
    let mut laptop = Authenticator::new(11, Kind::Es256, ORIGIN);
    let mut phone = Authenticator::new(12, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;

    // A session and its CSRF token alone don't add a passkey.
    let (status, _, body) = call_json(
        &hub,
        "/auth/enrol/start",
        &serde_json::json!({ "name": "Phone" }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");

    // A tap for another action, or from another session, doesn't count.
    let other = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
    for (grant, who) in [
        (
            confirm(&hub, &owner, &mut laptop, "create_token")
                .await
                .unwrap(),
            &owner,
        ),
        (
            confirm(&hub, &other, &mut laptop, "enrol").await.unwrap(),
            &owner,
        ),
    ] {
        let (status, ..) = call_json(
            &hub,
            "/auth/enrol/start",
            &serde_json::json!({ "name": "Phone", "grant": grant }),
            who,
        )
        .await;
        assert_eq!(status, StatusCode::FORBIDDEN);
    }

    // One tap, then the enrolment; the tap is used up by it.
    let grant = confirm(&hub, &owner, &mut laptop, "enrol").await.unwrap();
    let start = serde_json::json!({ "name": "Phone", "grant": grant });
    let (flow, opts) = enrol_start(&hub, &owner, start.clone()).await;
    let (status, ..) = call_json(&hub, "/auth/enrol/start", &start, &owner).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "a grant works once");
    let (status, _, body) = enrol_finish(&hub, &owner, &flow, &opts, &mut phone).await;
    assert_eq!(status, StatusCode::OK, "{body}");

    // The next sign-in with a key the owner already had says so, once; the new
    // key's own sign-in doesn't use that up.
    let by_phone = sign_in_with(&hub, &mut phone).await;
    let (_, _, page) = page_as(&hub, "/settings", &by_phone).await;
    assert!(!page.contains("A passkey was added"));
    let next = sign_in_with(&hub, &mut laptop).await;
    let (_, _, page) = page_as(&hub, "/settings", &next).await;
    assert!(page.contains("A passkey was added: Phone, "), "{page}");
    let (_, _, page) = page_as(&hub, "/settings", &next).await;
    assert!(!page.contains("A passkey was added"));
    let later = sign_in_with(&hub, &mut laptop).await;
    let (_, _, page) = page_as(&hub, "/", &later).await;
    assert!(!page.contains("A passkey was added"), "told once");
}

#[tokio::test]
async fn removing_a_passkey_asks_for_a_tap_and_ends_its_sessions() {
    let hub = hub();
    let mut laptop = Authenticator::new(21, Kind::Es256, ORIGIN);
    let mut phone = Authenticator::new(22, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    add_passkey(&hub, &owner, &mut laptop, &mut phone, "Phone").await;
    let on_phone = sign_in_with(&hub, &mut phone).await;
    let path = format!("/settings/keys/{}/remove", phone.id());

    let (status, location, _) = form_as(&hub, &path, &[("csrf", &owner.csrf)], &owner).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings?flash=unconfirmed_key");
    let laptop_action = format!("remove_key:{}", laptop.id());
    let wrong = confirm(&hub, &owner, &mut laptop, &laptop_action)
        .await
        .unwrap();
    let _ = form_as(
        &hub,
        &path,
        &[("csrf", &owner.csrf), ("grant", &wrong)],
        &owner,
    )
    .await;
    assert_eq!(writer_keys(&hub), 2, "a tap for another key");

    let sessions_before = stored_sessions(&hub);
    let grant = confirm(
        &hub,
        &owner,
        &mut laptop,
        &format!("remove_key:{}", phone.id()),
    )
    .await
    .unwrap();
    let (status, location, _) = form_as(
        &hub,
        &path,
        &[("csrf", &owner.csrf), ("grant", &grant)],
        &owner,
    )
    .await;
    assert_eq!(
        (status, location.as_str()),
        (StatusCode::SEE_OTHER, "/settings?flash=removed")
    );
    assert_eq!(writer_keys(&hub), 1);
    let (status, location, _) = page_as(&hub, "/settings", &on_phone).await;
    assert_eq!(
        (status, location.as_str()),
        (StatusCode::SEE_OTHER, "/signin?next=/settings"),
        "the removed key's session ended"
    );
    assert_eq!(stored_sessions(&hub), sessions_before - 1, "and on disk");
    let (status, _, settings_after) = page_as(&hub, "/settings", &owner).await;
    assert_eq!(status, StatusCode::OK, "other sessions stay");
    assert!(
        settings_after.contains("Locked — next sensitive action will ask for your passkey"),
        "removing a passkey clears sensitive-action verification: {settings_after}"
    );
}

#[tokio::test]
async fn signing_out_everywhere_ends_every_session() {
    let hub = hub();
    let mut laptop = Authenticator::new(31, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    let elsewhere = sign_in_with(&hub, &mut laptop).await;
    let (status, location, _) = form_as(
        &hub,
        "/settings/signout-everywhere",
        &[("csrf", &owner.csrf)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/signin?next=/settings");
    for b in [&owner, &elsewhere] {
        let (status, ..) = page_as(&hub, "/settings", b).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
    }
    assert_eq!(stored_sessions(&hub), 0);
    let restarted = Auth::open(&hub.state);
    let mut h = axum::http::HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{}={}", crate::auth::COOKIE, elsewhere.cookie)
            .parse()
            .unwrap(),
    );
    assert!(restarted.session(&h).is_none());
}

#[tokio::test]
async fn a_cli_token_asks_for_a_tap_and_is_shown_on_one_page_view() {
    let hub = hub();
    let mut laptop = Authenticator::new(41, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    let (status, location, _) = form_as(
        &hub,
        "/settings/tokens",
        &[("csrf", &owner.csrf), ("name", "desk")],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings?flash=unconfirmed#cli-tokens");
    let (_, _, page) = page_as(&hub, "/settings", &owner).await;
    assert!(!page.contains("mxtp login"));

    let grant = confirm(&hub, &owner, &mut laptop, "create_token")
        .await
        .unwrap();
    let fields = [
        ("csrf", owner.csrf.as_str()),
        ("name", "desk"),
        ("grant", &grant),
    ];
    let (status, location, body) = form_as(&hub, "/settings/tokens", &fields, &owner).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "post, then redirect: {body}");
    assert_eq!(location, "/settings#cli-tokens");
    assert!(!location.contains("mxtp") && !body.contains("mxtp login"));
    let (_, _, page) = page_as(&hub, "/settings", &owner).await;
    // The command asks for the token; it never carries it into shell history.
    assert!(
        page.contains(&format!(">mxtp login {ORIGIN}</pre>")),
        "{page}"
    );
    assert!(!page.contains("mxtp auth"), "{page}");
    assert!(
        page.contains("<pre class=\"ink-block wrap\" data-token>"),
        "{page}"
    );
    let (_, _, page) = page_as(&hub, "/settings", &owner).await;
    assert!(
        !page.contains("mxtp login") && !page.contains("data-token"),
        "a reload doesn't show it again"
    );
    assert!(page.contains("desk"));

    // The tap was used up: the same form again creates nothing.
    let (_, location, _) = form_as(&hub, "/settings/tokens", &fields, &owner).await;
    assert_eq!(location, "/settings?flash=unconfirmed#cli-tokens");
    // Only the session that made it sees it.
    let grant = confirm(&hub, &owner, &mut laptop, "create_token")
        .await
        .unwrap();
    let fields = [
        ("csrf", owner.csrf.as_str()),
        ("name", "desk2"),
        ("grant", &grant),
    ];
    let _ = form_as(&hub, "/settings/tokens", &fields, &owner).await;
    let other = sign_in_with(&hub, &mut laptop).await;
    let (_, _, page) = page_as(&hub, "/settings", &other).await;
    assert!(!page.contains("mxtp login"));
}

/// A signed-in enrolment started after a tap.
async fn signed_in_enrol_start(
    hub: &Hub,
    b: &Browser,
    key: &mut Authenticator,
) -> (String, serde_json::Value) {
    let grant = confirm(hub, b, key, "enrol").await.unwrap();
    enrol_start(hub, b, serde_json::json!({ "name": "C", "grant": grant })).await
}

#[tokio::test]
async fn enrolment_finishes_only_under_the_authority_it_started_with() {
    let hub = hub();
    let anon = Browser::default();
    let mut laptop = Authenticator::new(51, Kind::Es256, ORIGIN);
    let mut late = Authenticator::new(52, Kind::Es256, ORIGIN);

    // First run is claimed once, even by flows started while it was open.
    let (f1, o1) = enrol_start(&hub, &anon, serde_json::json!({ "name": "A" })).await;
    let (f2, o2) = enrol_start(&hub, &anon, serde_json::json!({ "name": "B" })).await;
    let (status, cookie, _) = enrol_finish(&hub, &anon, &f1, &o1, &mut laptop).await;
    assert_eq!(status, StatusCode::OK);
    let (status, cookie2, _) = enrol_finish(&hub, &anon, &f2, &o2, &mut late).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert!(cookie2.is_none());
    assert_eq!(writer_keys(&hub), 1);

    // A signed-in flow finishes only with the same live session.
    let owner = with_csrf(&hub, cookie.unwrap()).await;
    let other = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
    let (flow, opts) = signed_in_enrol_start(&hub, &owner, &mut laptop).await;
    let (status, ..) = enrol_finish(&hub, &other, &flow, &opts, &mut late).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "another session");
    let (flow, opts) = signed_in_enrol_start(&hub, &other, &mut laptop).await;
    let (status, ..) = form_as(&hub, "/auth/signout", &[("csrf", &other.csrf)], &other).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (status, ..) = enrol_finish(&hub, &other, &flow, &opts, &mut late).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "signed out meanwhile");
    let (status, ..) = enrol_finish(&hub, &anon, &flow, &opts, &mut late).await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    // A setup-link flow finishes only while that link is unused.
    let token =
        mixtape_signer::setup::issue(&hub.state, std::time::Duration::from_mins(15)).unwrap();
    let link = serde_json::json!({ "name": "D", "token": token });
    let (fa, oa) = enrol_start(&hub, &anon, link.clone()).await;
    let (fb, ob) = enrol_start(&hub, &anon, link).await;
    let (status, ..) = enrol_finish(&hub, &anon, &fa, &oa, &mut late).await;
    assert_eq!(status, StatusCode::OK);
    let mut third = Authenticator::new(53, Kind::Es256, ORIGIN);
    let (status, ..) = enrol_finish(&hub, &anon, &fb, &ob, &mut third).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "the link was used");
    assert_eq!(writer_keys(&hub), 2);
}

#[tokio::test]
async fn a_passkey_that_cannot_sign_updates_is_refused_at_enrolment() {
    let hub = hub();
    let anon = Browser::default();
    let (flow, opts) = enrol_start(&hub, &anon, serde_json::json!({ "name": "Old key" })).await;
    let params = opts["publicKey"]["pubKeyCredParams"].as_array().unwrap();
    assert_eq!(params.len(), 1, "{params:?}");
    assert_eq!(params[0]["alg"], -7, "ES256 only");
    let mut rsa = Authenticator::new(61, Kind::Rs256, ORIGIN);
    let (status, cookie, body) = enrol_finish(&hub, &anon, &flow, &opts, &mut rsa).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(
        body.contains("Add a passkey that can sign (ES256 or Ed25519)"),
        "{body}"
    );
    assert!(cookie.is_none());
    assert_eq!(writer_keys(&hub), 0);
    // First run is still open for a key that can sign.
    let mut laptop = Authenticator::new(62, Kind::Es256, ORIGIN);
    let _ = first_passkey(&hub, &mut laptop).await;
}

/// The background sync delegation the hub holds, as `/delegation/status` tells the
/// signed-in owner.
async fn sync_status(hub: &Hub, browser: &Browser) -> serde_json::Value {
    let (status, _, body) = page_as(hub, "/delegation/status", browser).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    serde_json::from_str(&body).unwrap()
}

/// Decision 0108: after the first passkey is added, the one sign-in tap also signs a
/// full-scope, never-expiring delegation, so background sync is on with no other tap.
/// Pause is remembered: signing in again doesn't undo it, and Resume is one tap.
#[tokio::test]
#[allow(clippy::too_many_lines)] // one journey: enrol, sign in, pause, sign in, resume
async fn one_sign_in_tap_turns_background_sync_on_for_good() {
    let hub = hub();
    let mut laptop = Authenticator::new(71, Kind::Es256, ORIGIN);

    // Enrolment asks the page to run the sign-in tap at once.
    let anon = Browser::default();
    let (flow, opts) = enrol_start(&hub, &anon, serde_json::json!({ "name": "Laptop" })).await;
    let (status, cookie, body) = enrol_finish(&hub, &anon, &flow, &opts, &mut laptop).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let enrolled: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(enrolled["verify"], true, "{enrolled}");
    let first = with_csrf(&hub, cookie.unwrap()).await;
    assert_eq!(sync_status(&hub, &first).await["active"], false);

    // The sign-in tap: its challenge is the delegation's, and it signs the browser in.
    let (status, _, body) = call_json(
        &hub,
        "/auth/signin/start",
        &serde_json::json!({ "next": "/" }),
        &anon,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let (flow, opts) = options(&body);
    assert_eq!(opts["publicKey"]["userVerification"], "required");
    assert_eq!(
        opts["publicKey"]["allowCredentials"][0]["id"],
        laptop.id(),
        "{opts}"
    );
    let credential = laptop.assert(&opts);
    let (status, cookie, body) = call_json(
        &hub,
        "/auth/signin/finish",
        &serde_json::json!({ "flow": flow, "credential": credential }),
        &anon,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let owner = with_csrf(&hub, cookie.unwrap()).await;
    let on = sync_status(&hub, &owner).await;
    assert_eq!(on["active"], true, "{on}");
    assert_eq!(on["never_expires"], true, "{on}");
    let store = crate::delegation::DelegationStore::open(&hub.state);
    let later = crate::clients::now() + 5 * 365 * 86_400;
    assert_eq!(
        store.scope(later),
        Some(mixtape_core::release::DelegationScope::Full)
    );
    let mode = fs::metadata(hub.state.join("delegation.json"))
        .unwrap()
        .permissions();
    assert_eq!(
        std::os::unix::fs::PermissionsExt::mode(&mode) & 0o777,
        0o600
    );
    let (_, _, home) = page_as(&hub, "/", &owner).await;
    assert!(!home.contains(">Turn on sync</button>"), "{home}");

    // A wrong tap signs nothing in and turns nothing on.
    let mut stranger = Authenticator::new(72, Kind::Es256, ORIGIN);
    let (_, _, body) = call_json(
        &hub,
        "/auth/signin/start",
        &serde_json::json!({ "next": "/" }),
        &anon,
    )
    .await;
    let (flow, opts) = options(&body);
    let (status, cookie, _) = call_json(
        &hub,
        "/auth/signin/finish",
        &serde_json::json!({ "flow": flow, "credential": stranger.assert(&opts) }),
        &anon,
    )
    .await;
    assert!(status.is_client_error() && cookie.is_none(), "{status}");

    // Pause: signing in again keeps it paused.
    let (status, location, _) = form_as(
        &hub,
        "/settings/sync/pause",
        &[("csrf", &owner.csrf)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings#sync");
    let paused = sync_status(&hub, &owner).await;
    assert_eq!(
        (&paused["active"], &paused["paused"]),
        (&serde_json::json!(false), &serde_json::json!(true))
    );
    let again = sign_in_with(&hub, &mut laptop).await;
    let again = with_csrf(&hub, again.cookie).await;
    assert_eq!(sync_status(&hub, &again).await["paused"], true);
    let (_, _, home) = page_as(&hub, "/", &again).await;
    assert!(home.contains(r#"data-sync-notice="paused""#), "{home}");

    // Resume: one tap.
    let (status, _, body) =
        call_json(&hub, "/delegation/start", &serde_json::json!({}), &again).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let start: serde_json::Value = serde_json::from_str(&body).unwrap();
    let tap = laptop.assert(&serde_json::json!({ "publicKey": start }));
    let credential = serde_json::json!({
        "credential_id": tap["rawId"],
        "authenticator_data": tap["response"]["authenticatorData"],
        "client_data_json": tap["response"]["clientDataJSON"],
        "signature": tap["response"]["signature"],
    });
    let (status, _, body) = call_json(
        &hub,
        "/delegation/finish",
        &serde_json::json!({ "pending": start["pending"], "credential": credential }),
        &again,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let resumed = sync_status(&hub, &again).await;
    assert_eq!(
        (&resumed["active"], &resumed["paused"]),
        (&serde_json::json!(true), &serde_json::json!(false))
    );
}
