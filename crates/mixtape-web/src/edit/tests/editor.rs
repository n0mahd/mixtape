//! Editor save, conflict, CSRF/Owner guard, redirect safety, and symlink refusal tests.

use std::fs;

use axum::http::{StatusCode, header};

use super::{Hub, ORIGIN, base_of, get, git, hub, post, send, urlencode};

/// After sign-in the hub goes back to `next`, which must be a page on this hub.
#[tokio::test]
async fn signing_in_returns_only_to_a_page_on_this_hub() {
    let hub = hub();
    let back = |next: &'static str| {
        let hub = &hub;
        async move {
            let path = format!("/signin?next={}", urlencode(next));
            let (status, location, _) = send(hub, get(hub, &path, true)).await;
            assert_eq!(status, StatusCode::SEE_OTHER, "{next:?}");
            location
        }
    };
    for good in ["/skills?scope=x", "/settings#cli-tokens", "/memory/a%20b"] {
        assert_eq!(back(good).await, good);
    }
    for bad in [
        "//evil.example",
        "https://evil.example",
        "javascript:x",
        "/\\evil.example",
        "/\t/evil.example",
        "/\n/evil.example",
        "/\r/evil.example",
        "/%09/evil.example",
        "/%0a/evil.example",
        "/%0d/evil.example",
        "/%5Cevil.example",
        "/%5c/evil.example",
        "/%2F/evil.example",
        "/%2fevil.example",
        "/%zz",
        "/caf\u{e9}",
    ] {
        assert_eq!(back(bad).await, "/", "{bad:?}");
    }
}

/// Routes whose handler takes `change::Owner`: a wrong token, another origin or no
/// session is refused before the handler runs, and nothing is committed or changed.
#[tokio::test]
async fn every_owner_route_refuses_before_its_handler_runs() {
    let hub = hub();
    let head = || git(&hub.knowledge, &["rev-parse", "HEAD"]);
    let before = head();
    let files = |hub: &Hub| {
        [
            "settings.json",
            "tokens.json",
            "sessions.json",
            "delegation.json",
        ]
        .map(|f| fs::read(hub.state.join(f)).ok())
    };
    let state_before = files(&hub);
    for path in [
        "/settings",
        "/settings/sync/pause",
        "/settings/tokens",
        "/settings/signout-everywhere",
        "/settings/passkey-window",
        "/settings/passkey-lock",
        "/auth/signout",
        "/send/review",
        "/machines/pair",
        "/machines/forget",
        "/skills/new",
        "/skills/bulk",
        "/skills/tidy",
        "/memory/bulk",
        "/import/skill",
        "/delegation/start",
        "/delegation/revoke",
    ] {
        for (csrf, origin, signed_in) in [
            ("wrong", ORIGIN, true),
            (hub.csrf.as_str(), "https://evil.test", true),
            (hub.csrf.as_str(), ORIGIN, false),
        ] {
            let req = post(&hub, path, &[("csrf", csrf)], origin, signed_in);
            let (status, ..) = send(&hub, req).await;
            assert_eq!(status, StatusCode::FORBIDDEN, "{path} {origin} {signed_in}");
        }
    }
    assert_eq!(head(), before);
    assert_eq!(files(&hub), state_before, "no state file changed");
    let (status, ..) = send(&hub, get(&hub, "/settings", true)).await;
    assert_eq!(status, StatusCode::OK, "the session is still live");
}

#[tokio::test]
async fn editing_needs_a_session() {
    let hub = hub();
    let (status, location, _) = send(&hub, get(&hub, "/memory/fact/edit", false)).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/signin?next=/memory/fact/edit");
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/fact/edit",
            &[("csrf", &hub.csrf), ("base", "x"), ("text", "x")],
            ORIGIN,
            false,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/fact/edit",
            &[("csrf", &hub.csrf), ("base", "x"), ("text", "x")],
            "https://evil.test",
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "another origin");
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/fact/edit",
            &[("csrf", "wrong"), ("base", "x"), ("text", "x")],
            ORIGIN,
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN, "bad csrf");
    assert!(
        fs::read_to_string(hub.knowledge.join("memory/fact.md"))
            .unwrap()
            .contains("Old body.")
    );
}

#[tokio::test]
async fn a_save_is_one_commit_of_one_file() {
    let hub = hub();
    fs::write(hub.knowledge.join("memory/other.md"), "dirty, not ours\n").unwrap();
    let (status, _, page) = send(&hub, get(&hub, "/memory/fact/edit", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("Old body."));
    let base = base_of(&page);
    let new = "---\r\nname: fact\r\ndescription: A fact\r\nmetadata:\r\n  type: user\r\n---\r\nNew body.\r\n";
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/memory/fact/edit",
            &[("csrf", &hub.csrf), ("base", &base), ("text", new)],
            ORIGIN,
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.starts_with("/memory/fact?saved="), "{location}");
    let on_disk = fs::read_to_string(hub.knowledge.join("memory/fact.md")).unwrap();
    assert!(on_disk.ends_with("New body.\n") && !on_disk.contains('\r'));
    assert_eq!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
        "Edit memory fact in Mixtape"
    );
    assert_eq!(
        git(
            &hub.knowledge,
            &["show", "--name-only", "--format=", "HEAD"]
        )
        .trim(),
        "memory/fact.md"
    );
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("memory/other.md")).unwrap(),
        "dirty, not ours\n"
    );
    let (_, _, view) = send(&hub, get(&hub, &location, true)).await;
    assert!(view.contains("Saved and committed as"));
    // The cached read of the store was dropped by the save, so the page is current.
    assert!(view.contains("New body."), "stale page after save");
}

#[tokio::test]
async fn a_save_from_the_page_script_answers_where_to_go_and_whether_to_send() {
    let hub = hub();
    let (_, _, page) = send(&hub, get(&hub, "/memory/fact/edit", true)).await;
    assert!(
        page.contains("data-send-on-save"),
        "sending is on by default"
    );
    let base = base_of(&page);
    let mut req = post(
        &hub,
        "/memory/fact/edit",
        &[
            ("csrf", &hub.csrf),
            ("base", &base),
            ("text", "---\nname: fact\n---\nNew.\n"),
        ],
        ORIGIN,
        true,
    );
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let saved: serde_json::Value = serde_json::from_str(&body).unwrap();
    let sha = git(&hub.knowledge, &["rev-parse", "--short=10", "HEAD"]);
    assert_eq!(
        saved["next"].as_str().unwrap(),
        format!("/memory/fact?saved={}", sha.trim())
    );
    // Never a tap per save (decision 0108): background sync sends it, or it waits for
    // sync to be turned on.
    assert_eq!(saved["send"], false);
    assert_eq!(saved["needs_passkey"], false);
    let (_, _, view) = send(
        &hub,
        get(
            &hub,
            &format!("/memory/fact?saved={}&notsent=1", sha.trim()),
            true,
        ),
    )
    .await;
    assert!(
        view.contains("Saved. Not on your machines yet") && view.contains(r#"data-action="send""#),
        "{view}"
    );
    let (_, _, view) = send(
        &hub,
        get(
            &hub,
            &format!("/memory/fact?saved={}&sent=1", sha.trim()),
            true,
        ),
    )
    .await;
    assert!(view.contains("Saved"), "{view}");

    // Project repos aren't sent to machines, so their saves don't ask for a tap.
    let (_, _, page) = send(&hub, get(&hub, "/skills/shop/stock/edit", true)).await;
    assert!(!page.contains("data-send-on-save"));
    let mut req = post(
        &hub,
        "/skills/shop/stock/edit",
        &[
            ("csrf", &hub.csrf),
            ("base", &base_of(&page)),
            ("text", "---\ndescription: Count\n---\nNew\n"),
        ],
        ORIGIN,
        true,
    );
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains(r#""send":false"#), "{body}");
}

#[tokio::test]
async fn a_file_changed_meanwhile_is_not_overwritten() {
    let hub = hub();
    let (_, _, page) = send(&hub, get(&hub, "/instructions/global/AGENTS.md/edit", true)).await;
    let base = base_of(&page);
    fs::write(
        hub.knowledge.join("AGENTS.md"),
        "# Rules\nchanged elsewhere\n",
    )
    .unwrap();
    git(&hub.knowledge, &["commit", "-qam", "elsewhere"]);
    let (status, _, page) = send(
        &hub,
        post(
            &hub,
            "/instructions/global/AGENTS.md/edit",
            &[("csrf", &hub.csrf), ("base", &base), ("text", "# Mine\n")],
            ORIGIN,
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(page.contains("changed since you opened it") && page.contains("# Mine"));
    assert!(
        fs::read_to_string(hub.knowledge.join("AGENTS.md"))
            .unwrap()
            .contains("changed elsewhere")
    );
}

#[tokio::test]
async fn a_refused_save_answers_the_page_script_in_json_so_it_never_posts_twice() {
    let hub = hub();
    let (_, _, page) = send(&hub, get(&hub, "/instructions/global/AGENTS.md/edit", true)).await;
    let base = base_of(&page);
    fs::write(hub.knowledge.join("AGENTS.md"), "# Rules\nelsewhere\n").unwrap();
    git(&hub.knowledge, &["commit", "-qam", "elsewhere"]);
    let mut req = post(
        &hub,
        "/instructions/global/AGENTS.md/edit",
        &[("csrf", &hub.csrf), ("base", &base), ("text", "# Mine\n")],
        ORIGIN,
        true,
    );
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::CONFLICT);
    let v: serde_json::Value = serde_json::from_str(&body).expect("JSON, not a page");
    assert!(
        v["error"]
            .as_str()
            .is_some_and(|e| e.contains("changed since you opened it")),
        "{body}"
    );
    assert!(
        fs::read_to_string(hub.knowledge.join("AGENTS.md"))
            .unwrap()
            .contains("elsewhere")
    );
}

#[tokio::test]
async fn projects_save_only_on_main() {
    let hub = hub();
    git(&hub.project, &["checkout", "-q", "-b", "feature"]);
    let (_, _, page) = send(&hub, get(&hub, "/skills/shop/stock/edit", true)).await;
    let base = base_of(&page);
    let (status, _, page) = send(
        &hub,
        post(
            &hub,
            "/skills/shop/stock/edit",
            &[
                ("csrf", &hub.csrf),
                ("base", &base),
                ("text", "---\ndescription: Count\n---\nNew\n"),
            ],
            ORIGIN,
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(page.contains("is on feature, not main"), "{page}");
    assert!(
        fs::read_to_string(hub.project.join(".agents/skills/stock/SKILL.md"))
            .unwrap()
            .ends_with("Body\n")
    );
}

#[tokio::test]
async fn links_are_not_edited_through() {
    let hub = hub();
    fs::write(hub.project.join("real.md"), "# Real\n").unwrap();
    fs::remove_file(hub.project.join("AGENTS.md")).unwrap();
    std::os::unix::fs::symlink("real.md", hub.project.join("AGENTS.md")).unwrap();
    let (status, _, body) = send(&hub, get(&hub, "/instructions/shop/AGENTS.md/edit", true)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(body.contains("link"), "{body}");
}
