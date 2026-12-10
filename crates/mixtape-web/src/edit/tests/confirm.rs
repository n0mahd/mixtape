//! Sensitive-action passkey confirmation, verification window, lock-now, desktop hand-off,
//! and cookie-sync confirmation grant tests.

use std::fs;

use axum::http::{StatusCode, header};

use super::{
    Browser, ORIGIN, call_json, confirm, first_passkey, form_as, hub, options, page_as,
    sign_in_with, with_csrf,
};
use crate::test_passkey::{Authenticator, Kind};

/// The desktop app signs in through the owner's browser (decision "The desktop app shows the hub itself and signs in through the browser"): the browser
/// approves its code with a fresh tap, and only the app's poll secret gets the session.
#[tokio::test]
async fn the_desktop_app_signs_in_through_an_approving_browser() {
    let hub = hub();
    let mut laptop = Authenticator::new(43, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    let app = Browser::default();
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/start",
        &serde_json::json!({ "next": "/skills" }),
        &app,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    let (poll, code) = (v["poll"].as_str().unwrap(), v["code"].as_str().unwrap());
    let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
    let id = approve.rsplit('/').next().unwrap();
    let poll_body = serde_json::json!({ "poll": poll });
    let polled = || call_json(&hub, "/auth/app/poll", &poll_body, &app);
    let (status, cookie, body) = polled().await;
    assert_eq!((status, cookie), (StatusCode::OK, None), "{body}");
    assert!(body.contains("waiting"));

    // Signed out, the link leads to sign-in and back.
    let (status, location, _) = page_as(&hub, approve, &Browser::default()).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.starts_with("/signin?next=%2Fauth%2Fapp%2Fapprove%2F")
            || location.starts_with("/signin?next=/auth/app/approve/"),
        "{location}"
    );
    let (_, _, page) = page_as(&hub, approve, &owner).await;
    assert!(
        page.contains(code) && page.contains(&format!("data-confirm=\"app_signin:{id}\"")),
        "{page}"
    );

    // Approving takes a fresh tap.
    let (status, ..) = form_as(&hub, approve, &[("csrf", &owner.csrf)], &owner).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(polled().await.1, None, "still waiting");
    assert_eq!(
        confirm(&hub, &owner, &mut laptop, "app_signin:nope").await,
        Err(StatusCode::BAD_REQUEST)
    );
    let grant = confirm(&hub, &owner, &mut laptop, &format!("app_signin:{id}"))
        .await
        .unwrap();
    let (status, _, page) = form_as(
        &hub,
        approve,
        &[("csrf", &owner.csrf), ("grant", &grant)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("Approved"), "{page}");

    // The approval link gets nothing; the poll secret gets a session, once.
    let (status, ..) = call_json(
        &hub,
        "/auth/app/poll",
        &serde_json::json!({ "poll": id }),
        &app,
    )
    .await;
    assert_eq!(status, StatusCode::GONE);
    let (status, cookie, body) = polled().await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("/skills"));
    let signed_in = with_csrf(&hub, cookie.unwrap()).await;
    assert_ne!(signed_in.csrf, "");
    assert_eq!(polled().await.0, StatusCode::GONE, "used up");
    let (status, ..) = call_json(
        &hub,
        "/auth/app/start",
        &serde_json::json!({}),
        &Browser::default(),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
}

/// A signed-in desktop app confirms a sensitive action through a dedicated browser
/// confirmation page: only the desktop session that started it gets the single-use grant.
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn the_desktop_app_confirms_sensitive_actions_through_an_approving_browser() {
    let hub = hub();
    let mut laptop = Authenticator::new(44, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

    // Signed-out callers or unknown actions are refused.
    let (status, ..) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &Browser::default(),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, ..) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "nope" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // Fresh sign-in immediately unlocks sensitive actions in Desktop (no hand-off).
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "fresh sign-in unlocks desktop immediately: {body}"
    );

    // Lock sensitive-action verification so Desktop must go through a browser hand-off.
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-lock",
        &[("csrf", &owner.csrf)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    // Start a hand-off for a valid action.
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    let (poll, code) = (v["poll"].as_str().unwrap(), v["code"].as_str().unwrap());
    let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
    let id = approve.rsplit('/').next().unwrap();
    let poll_body = serde_json::json!({ "poll": poll });

    // Waiting until approved; a different session can never claim it.
    let (status, _, body) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("waiting"));
    let (status, ..) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &owner).await;
    assert_eq!(status, StatusCode::GONE, "bound to desktop session");

    // The browser approval page shows the human summary, matching code, and passkey form.
    let (status, _, page) = page_as(&hub, approve, &owner).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains(code)
            && page.contains("Create a new CLI token.")
            && page.contains(&format!("data-confirm=\"app_confirm:{id}\"")),
        "{page}"
    );

    // Approving requires a fresh passkey tap for app_confirm:{id}.
    let (status, ..) = form_as(&hub, approve, &[("csrf", &owner.csrf)], &owner).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    let tap_grant = confirm(&hub, &owner, &mut laptop, &format!("app_confirm:{id}"))
        .await
        .unwrap();
    let (status, _, page) = form_as(
        &hub,
        approve,
        &[("csrf", &owner.csrf), ("grant", &tap_grant)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("Approved"), "{page}");

    // Desktop poll receives a single-use grant valid for `create_token` in its own session.
    let (status, _, body) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let grant = serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"]
        .as_str()
        .unwrap()
        .to_owned();
    assert_ne!(grant, "");
    let (status, ..) = call_json(&hub, "/auth/app/confirm/poll", &poll_body, &desktop).await;
    assert_eq!(status, StatusCode::GONE, "used up");

    // Using that grant from the desktop session succeeds.
    let (status, location, created) = form_as(
        &hub,
        "/settings/tokens",
        &[
            ("csrf", &desktop.csrf),
            ("name", "via-handoff"),
            ("grant", &grant),
        ],
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{created}");
    let (status, _, settings) = page_as(&hub, &location, &desktop).await;
    assert_eq!(status, StatusCode::OK);
    assert!(settings.contains("via-handoff"), "{settings}");

    // Now that the desktop session re-verified, a second sensitive action within 24h
    // returns a grant directly from /auth/app/confirm/start with no browser hand-off.
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "{body}"
    );
    assert!(
        v.get("approve").is_none(),
        "no second browser hand-off within configured window"
    );

    // The approving browser session is also unlocked across sessions.
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "enrol" }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "browser tap for app_confirm also unlocks browser: {body}"
    );
}

/// Sign-in and passkey taps unlock subsequent sensitive actions across sessions for the
/// configured window (default 24h), while new desktop sign-in approvals (`app_signin:`)
/// always require a fresh browser passkey tap.
#[tokio::test]
async fn sensitive_action_verification_lasts_24_hours_and_desktop_approvals_still_tap() {
    let hub = hub();
    let mut laptop = Authenticator::new(45, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;

    // Fresh sign-in immediately covers sensitive actions without a second prompt.
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "fresh sign-in unlocks sensitive actions immediately: {body}"
    );
    assert!(v.get("options").is_none(), "no second passkey prompt");

    // After locking, the next sensitive action asks for a WebAuthn passkey tap.
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-lock",
        &[("csrf", &owner.csrf)],
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(v.get("grant").is_none(), "locked session must tap");
    let (flow, opts) = options(&body);
    let cred = laptop.assert(&opts);
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/finish",
        &serde_json::json!({ "flow": flow, "credential": cred }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");

    // Second sensitive action within the window gets a single-use grant immediately.
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "enrol" }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "reuses verification window: {body}"
    );
    assert!(v.get("options").is_none(), "no second passkey prompt");

    // Cross-session desktop sign-in approval (`app_signin:`) STILL demands a fresh tap.
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/start",
        &serde_json::json!({ "next": "/" }),
        &Browser::default(),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let approve = serde_json::from_str::<serde_json::Value>(&body).unwrap()["approve"]
        .as_str()
        .unwrap()
        .to_owned();
    let id = approve.rsplit('/').next().unwrap();
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": format!("app_signin:{id}") }),
        &owner,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").is_none(),
        "desktop sign-in approval always taps"
    );
    assert!(v.get("options").is_some(), "{body}");

    // A fresh sign-in also immediately unlocks sensitive actions across sessions.
    let fresh = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &fresh,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "fresh passkey sign-in unlocks sensitive actions: {body}"
    );
}

/// Settings controls for the configurable sensitive-action passkey verification window:
/// shortening applies immediately without a passkey grant, `Always ask` forces a tap
/// every time, lengthening requires `settings:passkey-window` confirmation, invalid
/// values are rejected cleanly, and `Lock now` clears verification across all sessions.
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn configurable_passkey_window_settings_and_lock_now_work_end_to_end() {
    let hub = hub();
    let mut laptop = Authenticator::new(46, Kind::Es256, ORIGIN);
    let browser = first_passkey(&hub, &mut laptop).await;
    let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

    // Default Settings page shows 24h selected, unlocked status, Lock now, and helper note.
    let (status, _, page) = page_as(&hub, "/settings", &browser).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        page.contains("Sensitive-action verification")
            && page.contains(r#"data-confirm-above="86400""#)
            && page.contains(r#"value="86400" selected"#)
            && page.contains("Unlocked for sensitive actions (")
            && page.contains("Lock now")
            && page.contains("Applies across your browser and Mixtape Desktop."),
        "{page}"
    );

    // Invalid durations are rejected with 400 Bad Request.
    for bad in ["", "abc", "-1", "999", "120", "9999999"] {
        let (status, ..) = form_as(
            &hub,
            "/settings/passkey-window",
            &[("csrf", &browser.csrf), ("window", bad)],
            &browser,
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "bad window: {bad}");
    }

    // Shortening 24h -> 1h succeeds immediately with CSRF and no grant.
    let (status, location, _) = form_as(
        &hub,
        "/settings/passkey-window",
        &[("csrf", &browser.csrf), ("window", "3600")],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings?flash=window_saved#passkeys");
    let (_, _, page) = page_as(&hub, "/settings", &browser).await;
    assert!(page.contains(r#"value="3600" selected"#), "{page}");
    assert!(
        page.contains("Unlocked for sensitive actions (1h left)")
            || page.contains("Unlocked for sensitive actions (59m left)")
            || page.contains("Unlocked for sensitive actions (60m left)"),
        "shortening clamps active window: {page}"
    );

    // Lock now immediately clears verification across BOTH browser and desktop.
    let (status, location, _) = form_as(
        &hub,
        "/settings/passkey-lock",
        &[("csrf", &browser.csrf)],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings?flash=locked#passkeys");
    let (_, _, page) = page_as(&hub, "/settings", &browser).await;
    assert!(
        page.contains("Locked — next sensitive action will ask for your passkey"),
        "{page}"
    );
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(
        serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"].is_null(),
        "desktop is locked too: {body}"
    );

    // Browser passkey confirmation tap unlocks Desktop too (no hand-off!).
    let _ = confirm(&hub, &browser, &mut laptop, "create_token")
        .await
        .unwrap();
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(
        serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"].is_string(),
        "browser tap immediately unlocks desktop: {body}"
    );

    // Setting Always ask (0) applies immediately, locks, and forces a tap every time.
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[("csrf", &browser.csrf), ("window", "0")],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (_, _, page) = page_as(&hub, "/settings", &browser).await;
    assert!(page.contains(r#"value="0" selected"#), "{page}");
    assert!(
        page.contains("Locked — next sensitive action will ask for your passkey"),
        "{page}"
    );
    // Even right after a passkey tap, Always ask still prompts again on the next action.
    let _ = confirm(&hub, &browser, &mut laptop, "create_token")
        .await
        .unwrap();
    let (status, _, body) = call_json(
        &hub,
        "/auth/confirm/start",
        &serde_json::json!({ "action": "enrol" }),
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").is_none(),
        "Always ask must prompt every time"
    );
    assert!(v.get("options").is_some(), "{body}");

    // Lengthening Always ask (0) -> 7d (604800) without grant or with wrong grant is 403.
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[("csrf", &browser.csrf), ("window", "604800")],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let wrong = confirm(&hub, &browser, &mut laptop, "create_token")
        .await
        .unwrap();
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[
            ("csrf", &browser.csrf),
            ("window", "604800"),
            ("grant", &wrong),
        ],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    // Lengthening with a valid `settings:passkey-window` grant succeeds.
    let grant = confirm(
        &hub,
        &browser,
        &mut laptop,
        crate::edit::CONFIRM_PASSKEY_WINDOW,
    )
    .await
    .unwrap();
    let (status, location, _) = form_as(
        &hub,
        "/settings/passkey-window",
        &[
            ("csrf", &browser.csrf),
            ("window", "604800"),
            ("grant", &grant),
        ],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings?flash=window_saved#passkeys");
    let (_, _, page) = page_as(&hub, "/settings", &browser).await;
    assert!(page.contains(r#"value="604800" selected"#), "{page}");
    assert!(page.contains(r#"data-confirm-above="604800""#), "{page}");
}

/// Locking verification (`POST /settings/passkey-lock`) immediately invalidates minted
/// single-use grants and pending or already-approved desktop confirm hand-offs, and
/// `confirm_approve` / `confirm_poll` never re-unlock or extend `owner_verified_until`
/// without a fresh WebAuthn tap.
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn lock_now_invalidates_grants_and_handoffs_and_approve_never_extends_window() {
    let hub = hub();
    let mut laptop = Authenticator::new(47, Kind::Es256, ORIGIN);
    let browser = first_passkey(&hub, &mut laptop).await;
    let desktop = with_csrf(&hub, sign_in_with(&hub, &mut laptop).await.cookie).await;

    // 1. A grant minted before Lock now cannot be redeemed after Lock now.
    let pre_lock_grant = confirm(&hub, &browser, &mut laptop, "create_token")
        .await
        .unwrap();
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-lock",
        &[("csrf", &browser.csrf)],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (status, location, _) = form_as(
        &hub,
        "/settings/tokens",
        &[
            ("csrf", &browser.csrf),
            ("name", "after-lock"),
            ("grant", &pre_lock_grant),
        ],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        location, "/settings?flash=unconfirmed#cli-tokens",
        "Lock now must invalidate previously minted grants"
    );

    // 2. An approved desktop confirm hand-off waiting to be polled is invalidated by Lock
    //    now and cannot issue a grant or re-unlock Desktop.
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    let poll = v["poll"].as_str().unwrap().to_owned();
    let approve = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
    let id = approve.rsplit('/').next().unwrap();

    let tap_grant = confirm(&hub, &browser, &mut laptop, &format!("app_confirm:{id}"))
        .await
        .unwrap();
    let (status, _, _) = form_as(
        &hub,
        approve,
        &[("csrf", &browser.csrf), ("grant", &tap_grant)],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::OK);

    // Owner clicks Lock now before Desktop polls.
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-lock",
        &[("csrf", &browser.csrf)],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    // Desktop poll is now rejected (410 Gone) and Desktop remains locked.
    let (status, ..) = call_json(
        &hub,
        "/auth/app/confirm/poll",
        &serde_json::json!({ "poll": poll }),
        &desktop,
    )
    .await;
    assert_eq!(
        status,
        StatusCode::GONE,
        "Lock now must clear approved confirm hand-offs"
    );
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/start",
        &serde_json::json!({ "action": "create_token" }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").is_none(),
        "Desktop must stay locked after Lock now: {body}"
    );
    let poll2 = v["poll"].as_str().unwrap().to_owned();
    let approve2 = v["approve"].as_str().unwrap().strip_prefix(ORIGIN).unwrap();
    let id2 = approve2.rsplit('/').next().unwrap();

    // 3. Verify dynamic window copy on `/auth/app/confirm/{id}` matches the configured window.
    let (status, _, page) = page_as(&hub, approve2, &browser).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("for 24 hours."), "{page}");
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[("csrf", &browser.csrf), ("window", "3600")],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (status, _, page) = page_as(&hub, approve2, &browser).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("for 1 hour."), "{page}");
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[("csrf", &browser.csrf), ("window", "0")],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (status, _, page) = page_as(&hub, approve2, &browser).await;
    assert_eq!(status, StatusCode::OK);
    assert!(!page.contains("Approving also covers"), "{page}");

    // 4. Approving a desktop confirm hand-off while already unlocked (no fresh tap) does
    //    NOT extend `owner_verified_until` past its remaining time.
    let grant_24h = confirm(
        &hub,
        &browser,
        &mut laptop,
        crate::edit::CONFIRM_PASSKEY_WINDOW,
    )
    .await
    .unwrap();
    let (status, ..) = form_as(
        &hub,
        "/settings/passkey-window",
        &[
            ("csrf", &browser.csrf),
            ("window", "86400"),
            ("grant", &grant_24h),
        ],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);

    // Unlock via a real tap, clamp in-memory verification to 120s, and approve `approve2`
    // without a fresh WebAuthn tap (confirm_start grants directly since already unlocked).
    let _ = confirm(&hub, &browser, &mut laptop, "create_token")
        .await
        .unwrap();
    let auth = &hub.app_state.writer.as_ref().unwrap().auth;
    let short_window_until = crate::clients::now() + 120;
    auth.set_verified_until_for_test(short_window_until);
    let direct_grant = confirm(&hub, &browser, &mut laptop, &format!("app_confirm:{id2}"))
        .await
        .unwrap();
    let (status, _, _) = form_as(
        &hub,
        approve2,
        &[("csrf", &browser.csrf), ("grant", &direct_grant)],
        &browser,
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    let (status, _, body) = call_json(
        &hub,
        "/auth/app/confirm/poll",
        &serde_json::json!({ "poll": poll2 }),
        &desktop,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");

    let mut h = axum::http::HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{}={}", crate::auth::COOKIE, browser.cookie)
            .parse()
            .unwrap(),
    );
    let key = auth.session_key(&h).unwrap();
    let rem = auth.verified_remaining_secs(&key).unwrap();
    assert!(
        rem <= 120,
        "confirm_approve/confirm_poll must not extend owner_verified_until without a tap (rem={rem}s)"
    );
}

/// Cookie sync turns on only with a fresh tap for exactly that, and the tap is spent;
/// Revoke all needs its own.
#[tokio::test]
async fn cookie_sync_needs_its_own_fresh_tap() {
    let hub = hub();
    let mut laptop = Authenticator::new(43, Kind::Es256, ORIGIN);
    let owner = first_passkey(&hub, &mut laptop).await;
    let on = |grant: &str| {
        [
            ("csrf", owner.csrf.clone()),
            ("on", "1".to_owned()),
            ("grant", grant.to_owned()),
        ]
    };
    let post = |fields: [(&'static str, String); 3]| {
        let hub = &hub;
        let owner = &owner;
        async move {
            let f: Vec<(&str, &str)> = fields.iter().map(|(k, v)| (*k, v.as_str())).collect();
            form_as(hub, "/settings/cookies", &f, owner).await
        }
    };
    let is_on = || {
        fs::read(hub.state.join("settings.json"))
            .ok()
            .and_then(|b| serde_json::from_slice::<serde_json::Value>(&b).ok())
            .is_some_and(|v| v["cookies"] == true)
    };

    let (status, ..) = post(on("")).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "no tap, no cookie sync");
    // A tap for another action doesn't turn it on.
    let other = confirm(&hub, &owner, &mut laptop, "create_token")
        .await
        .unwrap();
    let (status, ..) = post(on(&other)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    let revoke = confirm(&hub, &owner, &mut laptop, "cookies_revoke_all")
        .await
        .unwrap();
    let (status, ..) = post(on(&revoke)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(!is_on());

    let grant = confirm(&hub, &owner, &mut laptop, "cookies_on")
        .await
        .unwrap();
    let (status, location, body) = post(on(&grant)).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(location, "/settings#browser-signins");
    assert!(is_on());
    let (_, _, page) = page_as(&hub, "/", &owner).await;
    assert!(
        page.contains("href=\"/cookies\""),
        "Cookies in the nav once on"
    );

    // Off needs no tap; on again can't reuse the spent grant.
    let off = [("csrf", owner.csrf.as_str()), ("on", "0")];
    let (status, ..) = form_as(&hub, "/settings/cookies", &off, &owner).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(!is_on());
    let (status, ..) = post(on(&grant)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "a grant is used once");

    // Revoke all: a cookies_on tap is refused, its own tap works.
    let grant = confirm(&hub, &owner, &mut laptop, "cookies_on")
        .await
        .unwrap();
    let _ = post(on(&grant)).await;
    let wrong = confirm(&hub, &owner, &mut laptop, "cookies_on")
        .await
        .unwrap();
    let fields = [("csrf", owner.csrf.as_str()), ("grant", wrong.as_str())];
    let (status, ..) = form_as(&hub, "/cookies/revoke-all", &fields, &owner).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    let right = confirm(&hub, &owner, &mut laptop, "cookies_revoke_all")
        .await
        .unwrap();
    let fields = [("csrf", owner.csrf.as_str()), ("grant", right.as_str())];
    let (status, location, body) = form_as(&hub, "/cookies/revoke-all", &fields, &owner).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(location, "/cookies");

    // Widening to a blocklist: another action's tap is refused, its own tap works.
    let blocklist = |grant: &str| {
        [
            ("csrf", owner.csrf.clone()),
            ("mode", "blocklist".to_owned()),
            ("grant", grant.to_owned()),
        ]
    };
    let wrong = confirm(&hub, &owner, &mut laptop, "cookies_on")
        .await
        .unwrap();
    let f = blocklist(&wrong);
    let f: Vec<(&str, &str)> = f.iter().map(|(k, v)| (*k, v.as_str())).collect();
    let (status, ..) = form_as(&hub, "/cookies/policy", &f, &owner).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let right = confirm(&hub, &owner, &mut laptop, "cookies_blocklist")
        .await
        .unwrap();
    let f = blocklist(&right);
    let f: Vec<(&str, &str)> = f.iter().map(|(k, v)| (*k, v.as_str())).collect();
    let (status, location, body) = form_as(&hub, "/cookies/policy", &f, &owner).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(location, "/cookies#policy");
}
