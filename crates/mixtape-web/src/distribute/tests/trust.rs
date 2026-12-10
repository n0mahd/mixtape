use axum::http::StatusCode;
use sha2::{Digest, Sha256};

use super::{
    CRED_ID, ORIGIN, SendHub, allow_ids, assertion_with, call, commit, review_page, write_keys,
};
use crate::distribute::{AutoReleaseOutcome, try_auto_release};

/// Simulates the historical live bug: enrolls `k2_cred` alongside `CRED_ID`, reopens the
/// hub, and saves a broken Update 2 carrying `[K1, K2]` self-signed by `K2`.
fn store_broken_self_signed_update_2(hub: SendHub, k2_cred: &[u8]) -> SendHub {
    write_keys(
        &hub.home.join("state"),
        &[("Laptop", 7, CRED_ID), ("Mixtape Desktop", 9, k2_cred)],
    );
    let hub = hub.reopen();
    let mut broken_manifest = hub.latest_manifest();
    broken_manifest.number = 2;
    broken_manifest.owner_keys = hub.writer().signer.owner_keys();
    let broken_bytes = serde_json::to_vec(&broken_manifest).unwrap();
    let broken_digest: [u8; 32] = Sha256::digest(&broken_bytes).into();
    let finish_json: serde_json::Value =
        serde_json::from_str(&assertion_with(9, k2_cred, &broken_digest, "unused")).unwrap();
    let broken_sig: mixtape_core::release::Signature =
        serde_json::from_value(finish_json["credential"].clone()).unwrap();
    let broken_release = mixtape_core::release::SignedRelease::owner(
        2,
        mixtape_signer::b64url(&broken_bytes),
        broken_sig,
    );
    let verify_hub = mixtape_verify::Hub {
        origin: ORIGIN,
        rp_id: "hub.test",
    };
    let verified_broken = mixtape_verify::verify_release(
        broken_release,
        &hub.writer().signer.owner_keys(),
        &verify_hub,
    )
    .unwrap();
    hub.writer().releases.save(&verified_broken).unwrap();
    hub
}

/// Enrolling a second passkey K2 after Update 1 ([K1]) must restrict Update 2's
/// signing prompt and verification to [K1] until Update 2 has been signed by K1;
/// once machines have Update 2 ([K1, K2]), Update 3 allows both K1 and K2.
#[tokio::test]
async fn newly_enrolled_passkey_cannot_sign_its_own_introduction_update() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];
    const UNKNOWN_CRED: &[u8] = &[9, 9, 9, 9];
    let k1_id = mixtape_signer::b64url(CRED_ID);
    let k2_id = mixtape_signer::b64url(K2_CRED);

    let hub = SendHub::new();
    hub.send_all().await;
    assert_eq!(hub.writer().releases.numbers(), vec![1]);
    let machine_keys_v1 = hub.latest_manifest().owner_keys;

    // Enroll K2 (e.g. Mixtape Desktop passkey) after Update 1.
    write_keys(
        &hub.home.join("state"),
        &[("Laptop", 7, CRED_ID), ("Mixtape Desktop", 9, K2_CRED)],
    );
    let hub = hub.reopen();

    // Update 2: /send/start must offer ONLY K1 (not K2) and include a plain-English note.
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(
        allow_ids(&opts),
        vec![k1_id.clone()],
        "K2 must not be offered to sign its own introduction: {opts}"
    );
    let expected_note =
        "Use an existing passkey (Laptop) once so your machines learn to trust Mixtape Desktop.";
    assert_eq!(opts["note"].as_str(), Some(expected_note), "{opts}");
    assert_eq!(opts["passkeyNote"].as_str(), Some(expected_note), "{opts}");

    // /send/finish must refuse a valid cryptographic assertion from K2.
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
    assert!(
        body.contains(
            "Use an existing passkey to send this update so your machines learn to trust the new one."
        ),
        "{body}"
    );
    assert_eq!(
        hub.writer().releases.numbers(),
        vec![1],
        "nothing stored when K2 tries to sign its own introduction"
    );

    // An assertion from a completely unknown (unenrolled) key still gets the generic refusal.
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let _ = hub.start(&id).await;
    let (status, body) = hub.sign_with(&id, 11, UNKNOWN_CRED).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
    assert!(
        body.contains("That signature didn't check out, so nothing was sent."),
        "{body}"
    );

    // Signing Update 2 with K1 succeeds and verifies against paired machines' pinned [K1].
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(allow_ids(&opts), vec![k1_id.clone()]);
    let (status, body) = hub.sign_with(&id, 7, CRED_ID).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);
    let r2 = hub.writer().releases.get(2).unwrap();
    let verify_hub = mixtape_verify::Hub {
        origin: ORIGIN,
        rp_id: "hub.test",
    };
    let verified_r2 = mixtape_verify::verify_release(r2, &machine_keys_v1, &verify_hub)
        .expect("paired machines trusting [K1] must accept Update 2");
    let machine_keys_v2 = verified_r2.manifest().owner_keys.clone();
    assert_eq!(machine_keys_v2.len(), 2);

    // Update 3: now machines trust [K1, K2], so both keys are eligible and K2 can sign!
    commit(&hub.knowledge, "after-k2.md");
    let opts = hub.start("").await;
    let allowed = allow_ids(&opts);
    assert_eq!(allowed.len(), 2, "{opts}");
    assert!(allowed.contains(&k1_id), "{opts}");
    assert!(allowed.contains(&k2_id), "{opts}");
    assert!(opts.get("passkeyNote").is_none(), "{opts}");
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
    let r3 = hub.writer().releases.get(3).unwrap();
    mixtape_verify::verify_release(r3, &machine_keys_v2, &verify_hub)
        .expect("paired machines trusting [K1, K2] must accept Update 3 signed by K2");
}

/// Recovery fold: if history already contains a broken self-signed Update 2 ([K1, K2]
/// signed by K2) after Update 1 ([K1] signed by K1), Update 3 is still buildable with
/// no new commits and restricts signing to [K1] so K1 can recover all paired machines.
#[tokio::test]
async fn recovery_fold_ignores_broken_self_signed_update_and_allows_resigning_with_trusted_key() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];
    let k1_id = mixtape_signer::b64url(CRED_ID);
    let k2_id = mixtape_signer::b64url(K2_CRED);

    let hub = SendHub::new();
    hub.send_all().await;
    let machine_keys_v1 = hub.latest_manifest().owner_keys;
    let hub = store_broken_self_signed_update_2(hub, K2_CRED);
    let verify_hub = mixtape_verify::Hub {
        origin: ORIGIN,
        rp_id: "hub.test",
    };

    // Even with zero new git commits, Send must NOT say "nothing new": it must build
    // Update 3 restricted to K1 so the owner can recover paired machines.
    let opts = hub.start("").await;
    assert!(
        opts.get("nothing").is_none(),
        "broken self-signed latest update must not short-circuit to Nothing: {opts}"
    );
    assert_eq!(
        allow_ids(&opts),
        vec![k1_id.clone()],
        "Update 3 must restrict signing to K1: {opts}"
    );
    assert_eq!(
        opts["passkeyNote"].as_str(),
        Some(
            "Use an existing passkey (Laptop) once so your machines learn to trust Mixtape Desktop."
        ),
        "{opts}"
    );

    // K2 is still refused for Update 3.
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");

    // Signing Update 3 with K1 succeeds and verifies against paired machines' pinned [K1].
    let opts = hub.start("").await;
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 7, CRED_ID).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);
    let r3 = hub.writer().releases.get(3).unwrap();
    mixtape_verify::verify_release(r3, &machine_keys_v1, &verify_hub)
        .expect("paired machines trusting [K1] recover on Update 3 signed by K1");

    // Now clicking Send again with no changes reports nothing new.
    let nothing = hub.start("").await;
    assert_eq!(nothing["nothing"], true, "{nothing}");

    // And Update 4 now allows both K1 and K2.
    commit(&hub.knowledge, "recovered.md");
    let opts = hub.start("").await;
    let allowed = allow_ids(&opts);
    assert!(
        allowed.contains(&k1_id) && allowed.contains(&k2_id),
        "{opts}"
    );
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

/// Fallback: if every previously trusted passkey has been removed, leaving only a
/// newly enrolled key K2, Send must fall back to K2 so the owner is never deadlocked.
#[tokio::test]
async fn fallback_allows_new_key_when_all_previously_trusted_keys_were_removed() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];
    let k2_id = mixtape_signer::b64url(K2_CRED);

    let hub = SendHub::new();
    hub.send_all().await;

    // Replace K1 with only K2 (e.g. lost device recovery).
    write_keys(&hub.home.join("state"), &[("Backup", 9, K2_CRED)]);
    let hub = hub.reopen();

    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(
        allow_ids(&opts),
        vec![k2_id],
        "fallback must allow K2 when no previously trusted key remains: {opts}"
    );
    assert!(opts.get("passkeyNote").is_none(), "{opts}");

    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);

    // With no further changes after the fallback send, Send reports nothing new.
    let nothing = hub.start("").await;
    assert_eq!(nothing["nothing"], true, "{nothing}");
}

/// Delegated updates between owner-signed updates do not reset the trusted key set,
/// and renaming a trusted passkey still matches by cryptographic identity.
#[tokio::test]
async fn trusted_signing_keys_survives_delegated_updates_and_key_rename() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];
    let k1_id = mixtape_signer::b64url(CRED_ID);

    let hub = SendHub::new();
    hub.send_all().await;

    // Turn on background sync and create a delegated Update 2.
    hub.unlock().await;
    commit(&hub.knowledge, "routine.md");
    assert!(matches!(
        try_auto_release(&hub.state).await,
        AutoReleaseOutcome::Released(2)
    ));

    // Rename K1 and add K2.
    write_keys(
        &hub.home.join("state"),
        &[("Work MacBook", 7, CRED_ID), ("Phone", 9, K2_CRED)],
    );
    let hub = hub.reopen();

    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(
        allow_ids(&opts),
        vec![k1_id],
        "renamed K1 must still match trusted identity and exclude K2: {opts}"
    );
    assert_eq!(
        opts["passkeyNote"].as_str(),
        Some("Use an existing passkey (Work MacBook) once so your machines learn to trust Phone."),
        "{opts}"
    );
}

/// Lost-device full key-replacement recovery (Update 1 [K1] -> remove K1 + enroll K2
/// -> fallback Update 2 [K2] signed by K2) establishes [K2] as the new trust anchor so
/// enrolling K3 afterwards still requires K2 to sign Update 3 and refuses K3.
#[tokio::test]
async fn lost_device_fallback_establishes_new_trust_anchor_for_future_enrollments() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];
    const K3_CRED: &[u8] = &[9, 10, 11, 12];
    let k2_id = mixtape_signer::b64url(K2_CRED);
    let k3_id = mixtape_signer::b64url(K3_CRED);

    let hub = SendHub::new();
    hub.send_all().await;

    // Lose K1: replace with only K2 and send fallback Update 2 ([K2], signed by K2).
    write_keys(&hub.home.join("state"), &[("Replacement", 9, K2_CRED)]);
    let hub = hub.reopen();
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(allow_ids(&opts), vec![k2_id.clone()]);
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);

    // Enroll K3 after recovery: Update 3 must require K2 and refuse K3.
    write_keys(
        &hub.home.join("state"),
        &[("Replacement", 9, K2_CRED), ("New Phone", 13, K3_CRED)],
    );
    let hub = hub.reopen();
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let opts = hub.start(&id).await;
    assert_eq!(
        allow_ids(&opts),
        vec![k2_id.clone()],
        "K3 must not sign its own introduction after K2 recovery: {opts}"
    );
    assert_eq!(
        opts["passkeyNote"].as_str(),
        Some(
            "Use an existing passkey (Replacement) once so your machines learn to trust New Phone."
        ),
        "{opts}"
    );
    let (status, body) = hub.sign_with(&id, 13, K3_CRED).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
    assert!(
        body.contains(
            "Use an existing passkey to send this update so your machines learn to trust the new one."
        ),
        "{body}"
    );
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2]);

    // Signing Update 3 with K2 succeeds, and Update 4 then accepts both K2 and K3.
    let opts = hub.start("").await;
    let (id, _page) = review_page(&hub, &opts).await;
    let _ = hub.start(&id).await;
    let (status, body) = hub.sign_with(&id, 9, K2_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(hub.writer().releases.numbers(), vec![1, 2, 3]);

    commit(&hub.knowledge, "after-k3.md");
    let opts = hub.start("").await;
    let allowed = allow_ids(&opts);
    assert!(
        allowed.contains(&k2_id) && allowed.contains(&k3_id),
        "{opts}"
    );
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 13, K3_CRED).await;
    assert_eq!(status, StatusCode::OK, "{body}");
}

/// Even with background sync active and `latest.owner_keys == current_keys`, a hub
/// carrying a broken self-signed latest update surfaces the Settings "Send update"
/// recovery button immediately without requiring the owner to pause sync first.
#[tokio::test]
async fn settings_offers_send_update_for_broken_self_signed_recovery_while_sync_is_active() {
    const K2_CRED: &[u8] = &[5, 6, 7, 8];

    let hub = SendHub::new();
    hub.send_all().await;

    // Enable background sync (delegation active).
    hub.unlock().await;

    // Enroll K2 and store a broken self-signed Update 2 ([K1, K2] signed by K2).
    let hub = store_broken_self_signed_update_2(hub, K2_CRED);

    // Sync is active, yet SyncView and /settings immediately offer "Send update".
    let sync = crate::delegation::SyncView::of(&hub.state, true).unwrap();
    assert!(sync.state.on(), "background sync is active");
    assert!(
        sync.offers_send(),
        "recovery must surface Send update while sync is active"
    );
    assert!(
        sync.needs_tap
            .as_deref()
            .is_some_and(|t| t.contains("existing passkey")),
        "{:?}",
        sync.needs_tap
    );
    let (status, settings) = call(&hub.app, hub.get("/settings")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(settings.contains("data-sync-needs-tap"), "{settings}");
    assert!(settings.contains("data-send-update"), "{settings}");

    // Signing recovery Update 3 with K1 clears the recovery notice while keeping sync on.
    let opts = hub.start("").await;
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign_with(&id, 7, CRED_ID).await;
    assert_eq!(status, StatusCode::OK, "{body}");

    let sync_after = crate::delegation::SyncView::of(&hub.state, true).unwrap();
    assert!(sync_after.state.on());
    assert!(!sync_after.offers_send(), "{:?}", sync_after.needs_tap);
    assert!(sync_after.needs_tap.is_none());
    let (status, settings_after) = call(&hub.app, hub.get("/settings")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        !settings_after.contains("data-sync-needs-tap"),
        "{settings_after}"
    );
}
