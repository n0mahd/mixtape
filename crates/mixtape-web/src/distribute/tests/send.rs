use axum::body::Body;
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::release::{Manifest, SourceId};
use sha2::{Digest, Sha256};
use tower::ServiceExt as _;

use super::{
    CRED_ID, LOGIN, ORIGIN, SendHub, add_hook, assertion, call, commit, git, post_form,
    review_page, set_exec, sha256_hex, write_keys,
};
use crate::distribute::{builds_waiting, status::compact_summary};

#[tokio::test]
async fn sending_needs_a_session() {
    let hub = SendHub::new();
    let (status, _) = call(&hub.app, hub.post("/send/start", "{}", false)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, _) = call(&hub.app, hub.post("/send/finish", "{}", false)).await;
    assert!(status.is_client_error(), "{status}");
    let wrong = Request::post("/send/start")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .header("x-mixtape-csrf", "wrong")
        .header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie),
        )
        .body(Body::from("{}"))
        .unwrap();
    assert_eq!(call(&hub.app, wrong).await.0, StatusCode::FORBIDDEN);
    assert!(hub.writer().releases.latest().is_none());
}

#[tokio::test]
async fn a_change_is_pushed_signed_and_sent_once() {
    let hub = SendHub::new();
    // Before the first update, Get started offers the one check that turns background
    // sync on; Home never offers a Send of its own (decision 0108).
    let (_, home) = call(&hub.app, hub.get("/")).await;
    assert!(
        home.contains(">Turn on sync</button>") && home.contains("of 3"),
        "{home}"
    );
    assert_eq!(home.matches(r#"data-action="send""#).count(), 0, "{home}");
    assert!(!home.contains("Nothing has been sent"), "{home}");

    // A saved but unpushed change in each store repo.
    let bare = hub.home.join("Knowledge.git");
    let knowledge_before = git(&bare, &["rev-parse", "main"]);
    commit(&hub.knowledge, "memory.md");
    commit(&hub.public, "skill.md");
    let public_upstream = git(&hub.public, &["rev-parse", "@{upstream}"]);
    let (status, body) = call(
        &hub.app,
        hub.post(
            "/send/start",
            r#"{"next":"/memory/fact?saved=abc&sent=1"}"#,
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let opts: serde_json::Value = serde_json::from_str(&body).unwrap();

    // Nothing leaves the hub before the passkey tap: neither Knowledge nor public
    // skills was pushed at /send/start.
    let head = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    assert_eq!(git(&bare, &["rev-parse", "main"]), knowledge_before);
    assert_eq!(
        git(&hub.home.join("skills.git"), &["rev-parse", "main"]),
        public_upstream
    );
    assert!(
        opts["note"]
            .as_str()
            .unwrap()
            .contains("Public skills reach your machines after you push them"),
        "{body}"
    );

    // The challenge is the digest of exactly the bytes that will be signed.
    let id = opts["pending"].as_str().unwrap().to_owned();
    let bytes = hub.pending_bytes(&id);
    assert_eq!(
        opts["challenge"].as_str().unwrap(),
        mixtape_signer::b64url(&Sha256::digest(&bytes))
    );
    assert_eq!(opts["rpId"], "hub.test");
    assert_eq!(opts["userVerification"], "required");
    assert_eq!(
        opts["allowCredentials"][0]["id"],
        mixtape_signer::b64url(CRED_ID)
    );
    assert!(opts["summary"].as_str().unwrap().starts_with("Update 1"));
    let manifest: Manifest = serde_json::from_slice(&bytes).unwrap();
    let ids: Vec<_> = manifest.sources.iter().map(|s| s.id.clone()).collect();
    assert_eq!(ids, vec![SourceId::Knowledge, SourceId::PublicSkills]);
    assert_eq!(manifest.sources[0].commit.as_str(), head);
    assert_eq!(manifest.sources[1].commit.as_str(), public_upstream);

    // A forged signature is refused: nothing is pushed and nothing is stored.
    let forged = assertion(b"some other digest", &id);
    let (status, _) = call(&hub.app, hub.post("/send/finish", &forged, true)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert_eq!(git(&bare, &["rev-parse", "main"]), knowledge_before);
    assert!(hub.writer().releases.latest().is_none());

    // Start again (the refused try used the pending update up) and sign it properly:
    // now Knowledge is pushed and the update is stored.
    let again = hub.start("").await;
    let id = again["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("/memory/fact?saved=abc&sent=1"), "{body}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), head);
    assert_eq!(
        git(&hub.home.join("skills.git"), &["rev-parse", "main"]),
        public_upstream
    );
    let sent = hub.writer().releases.latest().unwrap();
    assert_eq!(sent.number, 1);

    // Nothing new: no tap asked for.
    let (status, body) = call(&hub.app, hub.post("/send/start", "{}", true)).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let nothing: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(nothing["nothing"], true, "{body}");
    assert_eq!(nothing["next"], "/settings#updates");

    // Settings lists the update; the home page counts what's waiting.
    let (_, settings) = call(&hub.app, hub.get("/settings")).await;
    assert!(
        settings.contains("Update 1 · ") && settings.contains(" · Laptop"),
        "{settings}"
    );
    assert!(!settings.to_lowercase().contains("release"), "{settings}");
    commit(&hub.knowledge, "another.md");
    // Only the new Knowledge commit: the public skill commit isn't pushed, so Send
    // couldn't deliver it and it isn't counted. With sync not on, Settings offers the
    // owner-signed Send for it.
    let (_, settings) = call(&hub.app, hub.get("/settings")).await;
    assert!(
        settings.contains("1 change isn&#39;t on your machines yet"),
        "{settings}"
    );
    assert!(settings.contains("data-send-update"), "{settings}");
    // Home asks only for the one check that turns sync on.
    let (_, home) = call(&hub.app, hub.get("/")).await;
    assert_eq!(home.matches(r#"data-action="send""#).count(), 0, "{home}");
    assert!(home.contains(">Turn on sync</button>"), "{home}");
}

#[tokio::test]
async fn the_old_releases_page_moved_to_settings() {
    let hub = SendHub::new();
    let res = hub.app.clone().oneshot(hub.get("/releases")).await.unwrap();
    assert!(res.status().is_redirection());
    assert_eq!(res.headers()[header::LOCATION], "/settings#updates");
    let (_, home) = call(&hub.app, hub.get("/")).await;
    assert!(
        !home.contains("/releases") && !home.contains("Releases"),
        "nav item gone"
    );
}

#[tokio::test]
async fn an_unchanged_hooks_send_is_one_tap() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    hub.send_all().await;
    std::fs::create_dir_all(hub.knowledge.join("memory")).unwrap();
    commit(&hub.knowledge, "memory/a.md");
    let opts = hub.start("").await;
    assert!(opts["review"].is_null(), "no page: {opts}");
    assert!(opts["challenge"].is_string(), "{opts}");
    assert_eq!(opts["summary"], "Update 2 · 1 note changed");
    let (status, body) = hub.sign(opts["pending"].as_str().unwrap()).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    // The notice after sending names what else changed outside Mixtape.
    let (_, page) = call(&hub.app, hub.get("/?sent=1")).await;
    assert!(page.contains("1 note changed outside Mixtape"), "{page}");
}

#[tokio::test]
async fn first_send_lists_every_hook() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    add_hook(&hub.knowledge, "notify", "echo notify\n");
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    for text in [
        "guard",
        "notify",
        "echo guard",
        "echo notify",
        "Before a tool runs · Bash",
        "Laptop",
        "Trusted by your machines",
        ">Not now<",
    ] {
        assert!(page.contains(text), "{text}: {page}");
    }
    let main = page[page.find("<main").unwrap()..].to_lowercase();
    for word in ["manifest", "release", "tree", "executable"] {
        assert!(!main.contains(word), "{word}: {main}");
    }
    assert!(hub.writer().releases.latest().is_none(), "nothing sent yet");
}

#[tokio::test]
async fn a_deleted_hook_needs_no_look() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    hub.send_all().await;
    std::fs::remove_dir_all(hub.knowledge.join("hooks/guard")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "Remove guard"]);
    let opts = hub.start("").await;
    assert!(opts["review"].is_null(), "{opts}");
    assert!(opts["challenge"].is_string(), "{opts}");
}

#[tokio::test]
async fn a_changed_hook_shows_its_diff() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    hub.send_all().await;
    std::fs::write(hub.knowledge.join("hooks/guard/run.sh"), "echo louder\n").unwrap();
    git(&hub.knowledge, &["commit", "-q", "-am", "Louder"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains(r#"<span class="d-del">-echo guard</span>"#),
        "{page}"
    );
    assert!(
        page.contains(r#"<span class="d-add">+echo louder</span>"#),
        "{page}"
    );
    assert!(page.contains("Changed hook"), "{page}");
    assert!(
        !page.contains("Trusted by your machines"),
        "only on the first"
    );
}

#[tokio::test]
async fn a_hook_whose_script_isnt_executable_says_so() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    set_exec(&hub.knowledge.join("hooks/guard/run.sh"), false);
    git(&hub.knowledge, &["commit", "-q", "-am", "Plain"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains("isn't marked as runnable, so your machines will skip this hook"),
        "{page}"
    );
    set_exec(&hub.knowledge.join("hooks/guard/run.sh"), true);
    git(&hub.knowledge, &["commit", "-q", "-am", "Runnable"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(!page.contains("marked as runnable"), "{page}");
}

#[tokio::test]
async fn a_hook_naming_paths_outside_its_folder_says_so() {
    let hub = SendHub::new();
    add_hook(
        &hub.knowledge,
        "guard",
        "#!/bin/sh\npython3 ~/.claude/hooks/guard.py --config ~/notes/g.json\n",
    );
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(page.contains("data-outside"), "{page}");
    assert!(
        !page.contains("data-carries"),
        "it carries nothing yet: {page}"
    );
    assert!(
        page.contains(
            "~/<wbr>.claude/<wbr>hooks/<wbr>guard.py, ~/<wbr>notes/<wbr>g.json</span>, outside its folder."
        ),
        "{page}"
    );
    hub.send_all().await;

    // A changed hook is read again; one calling its own copy names nothing outside.
    std::fs::write(
        hub.knowledge.join("hooks/guard/run.sh"),
        "#!/bin/sh\npython3 \"$(dirname \"$0\")/guard.py\"\n",
    )
    .unwrap();
    std::fs::write(hub.knowledge.join("hooks/guard/guard.py"), "print(1)\n").unwrap();
    let toml = hub.knowledge.join("hooks/guard/hook.toml");
    let text = std::fs::read_to_string(&toml).unwrap();
    std::fs::write(&toml, format!("{text}machines = [\"box\"]\n")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "Carry"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(page.contains("Changed hook"), "{page}");
    assert!(!page.contains("data-outside"), "{page}");
    assert!(
        page.contains(
            "Carries <span class=\"mono\">guard.py</span>. Read it for keys before sending."
        ),
        "{page}"
    );
    assert!(!page.contains("no secret"), "{page}");
    assert!(page.contains("Runs only on box."), "{page}");
}

#[tokio::test]
async fn the_update_signed_is_the_one_shown() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    let opts = hub.start("").await;
    let id = opts["review"]
        .as_str()
        .unwrap()
        .trim_start_matches("/send/review/")
        .to_owned();

    // It can't be signed before its page is shown.
    let early = hub.start(&id).await;
    assert!(early["challenge"].is_null(), "{early}");
    assert!(early["review"].is_string(), "{early}");
    let digest: [u8; 32] = Sha256::digest(hub.pending_bytes(&id)).into();
    let (status, _) = call(
        &hub.app,
        hub.post("/send/finish", &assertion(&digest, &id), true),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    let opts = hub.start("").await;
    let (id, page) = review_page(&hub, &opts).await;
    assert!(page.contains("echo guard") && !page.contains("echo late"));
    let shown: Manifest = serde_json::from_slice(&hub.pending_bytes(&id)).unwrap();
    let shown_commit = shown.sources[0].commit.as_str().to_owned();

    // A new hook is committed and pushed after the page was built.
    add_hook(&hub.knowledge, "late", "echo late\n");
    git(&hub.knowledge, &["push", "-q"]);
    let late_head = git(&hub.knowledge, &["rev-parse", "HEAD"]);

    let opts = hub.start(&id).await;
    assert_eq!(
        opts["challenge"].as_str().unwrap(),
        mixtape_signer::b64url(&Sha256::digest(hub.pending_bytes(&id)))
    );
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let stored = hub.latest_manifest();
    assert_eq!(stored.sources[0].commit.as_str(), shown_commit);
    assert_ne!(shown_commit, late_head);
    let hooks = git(
        &hub.knowledge,
        &["ls-tree", "--name-only", &shown_commit, "hooks/"],
    );
    assert!(
        hooks.contains("hooks/guard") && !hooks.contains("hooks/late"),
        "{hooks}"
    );

    // The next send asks about the late hook.
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains("echo late") && !page.contains("echo guard"),
        "{page}"
    );
}

#[tokio::test]
async fn a_new_passkey_needs_a_look_and_is_what_gets_signed() {
    let hub = SendHub::new();
    hub.send_all().await;
    write_keys(
        &hub.home.join("state"),
        &[("Laptop", 7, CRED_ID), ("Phone", 9, &[5, 6, 7, 8])],
    );
    let hub = hub.reopen();
    let opts = hub.start("").await;
    let (id, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains("This update adds the passkey &#39;Phone&#39;"),
        "{page}"
    );
    let opts = hub.start(&id).await;
    assert!(opts["challenge"].is_string(), "{opts}");
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let mut names: Vec<String> = hub
        .latest_manifest()
        .owner_keys
        .into_iter()
        .map(|k| k.name)
        .collect();
    names.sort();
    assert_eq!(names, vec!["Laptop", "Phone"]);
}

/// An update the passkey signs names the mxtp builds in `dist` by digest; a new one
/// alone is worth sending, is said calmly on Home and Settings until then, and is shown
/// on the check page before the tap.
#[tokio::test]
async fn a_new_mxtp_build_is_named_shown_before_the_tap_and_signed() {
    let hub = SendHub::new();
    hub.send_all().await;
    let hex = |b: &[u8]| sha256_hex(std::str::from_utf8(b).unwrap());
    let first = hub.latest_manifest().client_builds;
    assert_eq!(first.len(), 1);
    assert_eq!(first["linux-x86_64"].sha256, hex(b"build"));
    assert!(builds_waiting(&hub.state).await.is_none());

    let dist = hub.home.join("state/dist");
    std::fs::write(dist.join("mxtp-linux-x86_64"), b"build two").unwrap();
    std::fs::write(dist.join("mxtp-macos-aarch64"), b"mac").unwrap();
    let note = "New mxtp builds for linux-x86_64, macos-aarch64 are ready. They go out with your next passkey-signed update.";
    assert_eq!(builds_waiting(&hub.state).await.as_deref(), Some(note));
    for page in ["/", "/settings"] {
        let (status, html) = call(&hub.app, hub.get(page)).await;
        assert_eq!(status, StatusCode::OK);
        assert!(html.contains(note), "{page}: {html}");
    }

    let opts = hub.start("").await;
    let (id, page) = review_page(&hub, &opts).await;
    assert!(page.contains("mxtp builds"), "{page}");
    let short = |b: &[u8]| hex(b)[..12].to_owned();
    assert!(
        page.contains(&format!(
            "New build {} (was {})",
            short(b"build two"),
            short(b"build")
        )),
        "{page}"
    );
    assert!(
        page.contains(&format!("New build {}", short(b"mac"))),
        "{page}"
    );
    assert!(page.contains(r#"data-build="macos-aarch64""#), "{page}");
    let opts = hub.start(&id).await;
    assert!(opts["challenge"].is_string(), "{opts}");
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let signed = hub.latest_manifest().client_builds;
    assert_eq!(signed["linux-x86_64"].sha256, hex(b"build two"));
    assert_eq!(signed["macos-aarch64"].sha256, hex(b"mac"));
    assert!(builds_waiting(&hub.state).await.is_none());
    let (_, html) = call(&hub.app, hub.get("/")).await;
    assert!(!html.contains("mxtp build"), "{html}");
}

#[tokio::test]
async fn sending_with_nothing_new_says_so_and_sends_nothing() {
    let hub = SendHub::new();
    hub.send_all().await;
    let opts = hub.start("").await;
    assert_eq!(opts["nothing"], true, "{opts}");
    assert_eq!(opts["message"], "Your machines already have everything.");
    let form = format!("csrf={}&next=%2F%3Fsent%3D1&back=%2F", hub.csrf);
    let (status, _) = call(&hub.app, post_form(&hub, "/send/review", form)).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (_, settings) = call(&hub.app, hub.get("/settings?flash=nothing")).await;
    assert!(settings.contains("Your machines already have everything."));
    assert_eq!(hub.writer().releases.numbers(), vec![1]);
}

#[tokio::test]
async fn the_check_page_works_without_the_script() {
    let hub = SendHub::new();
    add_hook(&hub.knowledge, "guard", "echo guard\n");
    let form = format!("csrf={}&next=%2F%3Fsent%3D1&back=%2F", hub.csrf);
    let res = hub
        .app
        .clone()
        .oneshot(post_form(&hub, "/send/review", form))
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::SEE_OTHER);
    let to = res.headers()[header::LOCATION].to_str().unwrap().to_owned();
    assert!(to.starts_with("/send/review/"), "{to}");
    let (_, page) = call(&hub.app, hub.get(&to)).await;
    assert!(
        page.contains("echo guard") && page.contains(r#"href="/">Not now"#),
        "{page}"
    );
}

#[tokio::test]
async fn the_line_beside_the_tap_counts_what_changed() {
    let hub = SendHub::new();
    hub.send_all().await;
    std::fs::write(hub.knowledge.join("AGENTS.md"), "# Rules, changed\n").unwrap();
    for skill in ["a", "b"] {
        let dir = hub.knowledge.join("skills").join(skill);
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("SKILL.md"), format!("---\nname: {skill}\n---\n")).unwrap();
    }
    git(&hub.knowledge, &["add", "-A"]);
    git(
        &hub.knowledge,
        &["commit", "-q", "-m", "Edit AGENTS.md in Mixtape"],
    );
    let opts = hub.start("").await;
    assert_eq!(opts["summary"], "Update 2 · AGENTS.md and 2 skills changed");
}

#[tokio::test]
async fn links_in_a_hook_folder_are_flagged() {
    use std::os::unix::fs::symlink;
    let hub = SendHub::new();
    std::fs::create_dir_all(hub.knowledge.join("lib")).unwrap();
    std::fs::write(hub.knowledge.join("lib/real.sh"), "echo real\n").unwrap();
    add_hook(&hub.knowledge, "linked", "unused\n");
    let script = hub.knowledge.join("hooks/linked/run.sh");
    std::fs::remove_file(&script).unwrap();
    symlink("../../lib/real.sh", &script).unwrap();
    add_hook(&hub.knowledge, "helped", ". ./helper.sh\n");
    symlink(
        "../../lib/real.sh",
        hub.knowledge.join("hooks/helped/helper.sh"),
    )
    .unwrap();
    std::fs::create_dir_all(hub.knowledge.join("elsewhere/far")).unwrap();
    std::fs::write(hub.knowledge.join("elsewhere/far/hook.toml"), "x").unwrap();
    symlink("../elsewhere/far", hub.knowledge.join("hooks/far")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "links"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    for text in [
        "Its script is a link, so your machines will skip this hook.",
        "Its folder holds a link (helper.sh), so your machines will skip this hook.",
        "Its folder is a link (to ../elsewhere/far), so your machines will skip this hook.",
        "A link to ../../lib/real.sh",
    ] {
        assert!(page.contains(text), "{text}: {page}");
    }
}

#[tokio::test]
async fn a_linked_hooks_folder_is_flagged() {
    use std::os::unix::fs::symlink;
    let hub = SendHub::new();
    hub.send_all().await;
    std::fs::create_dir_all(hub.knowledge.join("stuff")).unwrap();
    std::fs::write(hub.knowledge.join("stuff/x"), "x").unwrap();
    symlink("stuff", hub.knowledge.join("hooks")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "link hooks"]);
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains("The hooks folder is a link, so your machines will skip every hook."),
        "{page}"
    );
}

#[tokio::test]
async fn send_start_and_check_page_never_push_before_the_tap() {
    let hub = SendHub::new();
    let bare = hub.home.join("Knowledge.git");
    let before = git(&bare, &["rev-parse", "main"]);

    add_hook(&hub.knowledge, "guard", "echo guard\n");
    let head = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    let head_tree = git(&hub.knowledge, &["rev-parse", "HEAD^{tree}"]);
    assert_ne!(head, before);

    // Opening Check before sending and preparing passkey options must not push.
    let opts = hub.start("").await;
    assert_eq!(git(&bare, &["rev-parse", "main"]), before);
    let (id, page) = review_page(&hub, &opts).await;
    assert!(page.contains("echo guard"), "{page}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), before);
    let sign_opts = hub.start(&id).await;
    assert!(sign_opts["challenge"].is_string(), "{sign_opts}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), before);

    // An invalid signature must not push and must store nothing.
    let bad = assertion(b"wrong challenge", &id);
    let (status, _) = call(&hub.app, hub.post("/send/finish", &bad, true)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert_eq!(git(&bare, &["rev-parse", "main"]), before);
    assert!(hub.writer().releases.latest().is_none());

    // A valid tap pushes the exact pinned commit and stores the update.
    let opts = hub.start("").await;
    let (id, _) = review_page(&hub, &opts).await;
    let _ = hub.start(&id).await;
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), head);
    let stored = hub.latest_manifest();
    assert_eq!(stored.sources[0].commit.as_str(), head);
    assert_eq!(stored.sources[0].tree.as_str(), head_tree);
}

#[tokio::test]
async fn a_failed_push_in_send_finish_stores_nothing() {
    let hub = SendHub::new();
    let bare = hub.home.join("Knowledge.git");
    let backup = hub.home.join("Knowledge.git.aside");

    commit(&hub.knowledge, "memory.md");
    let head = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    let opts = hub.start("").await;
    let id = opts["pending"].as_str().unwrap().to_owned();

    // Break the remote after start: pushing in /send/finish fails and stores no update.
    std::fs::rename(&bare, &backup).unwrap();
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body.contains("Knowledge couldn't be pushed, so nothing was sent"),
        "{body}"
    );
    assert!(
        hub.writer().releases.latest().is_none(),
        "a failed push must store nothing"
    );
    assert_eq!(hub.writer().releases.numbers(), Vec::<u64>::new());

    // Once the remote is reachable again, sending succeeds and stores Update 1.
    std::fs::rename(&backup, &bare).unwrap();
    let opts = hub.start("").await;
    let id = opts["pending"].as_str().unwrap().to_owned();
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), head);
    assert_eq!(hub.writer().releases.numbers(), vec![1]);
}

#[tokio::test]
async fn send_finish_pushes_only_the_pinned_commit_not_later_local_commits() {
    let hub = SendHub::new();
    let bare = hub.home.join("Knowledge.git");
    let before = git(&bare, &["rev-parse", "main"]);

    add_hook(&hub.knowledge, "guard", "echo guard\n");
    let pinned = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    let opts = hub.start("").await;
    let (id, page) = review_page(&hub, &opts).await;
    assert!(page.contains("echo guard"), "{page}");
    assert_eq!(git(&bare, &["rev-parse", "main"]), before);

    // An unreviewed commit lands locally before the owner taps.
    add_hook(&hub.knowledge, "late", "echo late\n");
    let late = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    assert_ne!(pinned, late);

    let _ = hub.start(&id).await;
    let (status, body) = hub.sign(&id).await;
    assert_eq!(status, StatusCode::OK, "{body}");

    // Only the reviewed, pinned commit reached the remote; the later commit stayed local.
    assert_eq!(git(&bare, &["rev-parse", "main"]), pinned);
    assert_ne!(git(&bare, &["rev-parse", "main"]), late);
    assert_eq!(hub.latest_manifest().sources[0].commit.as_str(), pinned);
    assert_eq!(
        git(&hub.knowledge, &["rev-list", "--count", "@{u}..HEAD"]),
        "1"
    );

    // The next send surfaces the late hook for review.
    let opts = hub.start("").await;
    let (_, page) = review_page(&hub, &opts).await;
    assert!(
        page.contains("echo late") && !page.contains("echo guard"),
        "{page}"
    );
}

#[tokio::test]
async fn settings_history_summarizes_commits_caps_at_five_and_places_push_in_sync() {
    let hub = SendHub::new();
    std::fs::create_dir_all(hub.knowledge.join("memory")).unwrap();
    for i in 1..=7 {
        std::fs::write(
            hub.knowledge.join(format!("memory/note-{i}.md")),
            format!("---\nname: note-{i}\n---\nBody {i}.\n"),
        )
        .unwrap();
        git(&hub.knowledge, &["add", "-A"]);
        git(
            &hub.knowledge,
            &["commit", "-q", "-m", &format!("Add note-{i} in Mixtape")],
        );
        hub.send_all().await;
    }
    let (status, page) = call(&hub.app, hub.get("/settings")).await;
    assert_eq!(status, StatusCode::OK);
    // Most recent commit summary shows on update 7, and older updates collapse past 5.
    assert!(page.contains("Add note-7 in Mixtape"), "{page}");
    assert!(page.contains("Show older updates (2 remaining)"), "{page}");
    assert!(page.contains(r#"data-capped="5""#), "{page}");
    // Push project repos lives inside #sync, before #updates.
    let sync_at = page.find(r#"id="sync""#).unwrap();
    let push_at = page.find(r#"name="push_after_save""#).unwrap();
    let updates_at = page.find(r#"id="updates""#).unwrap();
    assert!(
        sync_at < push_at && push_at < updates_at,
        "Push project repos should sit inside #sync before #updates"
    );
    // Add a passkey has a proper labeled row.
    assert!(page.contains("Backup device or security key"), "{page}");

    // Unpaired tracked machine card carries a crisp Pair action button.
    hub.writer().machines.add("workstation").unwrap();
    let (status, machines_page) = call(&hub.app, hub.get("/machines")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        machines_page.contains(r#"aria-label="Pair workstation""#),
        "{machines_page}"
    );
}

#[test]
fn compact_summary_masks_secrets_in_commit_subjects() {
    let token = format!("ghp_{}", "a1b2c3".repeat(6));
    let raw = format!("Update config with {token} and API_KEY=topsecret123");
    let out = compact_summary(&raw);
    assert!(!out.contains(&token), "secret leaked in summary: {out}");
    assert!(
        !out.contains("topsecret123"),
        "env secret leaked in summary: {out}"
    );
    assert!(out.contains("Update config with"), "{out}");
}

#[tokio::test]
async fn send_finish_passkey_tap_unlocks_sensitive_actions_across_sessions() {
    let hub = SendHub::new();
    let desktop_cookie = hub.writer().auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{}={desktop_cookie}", crate::auth::COOKIE)
            .parse()
            .unwrap(),
    );
    let desktop_csrf = hub.writer().auth.session(&h).unwrap().csrf;
    let desktop_key = hub.writer().auth.session_key(&h).unwrap();

    // Lock verification across all sessions before sending an update.
    hub.writer().auth.lock_verification();
    assert!(!hub.writer().auth.is_verified(&desktop_key));

    // Signing an update via `/send/finish` verifies a real passkey tap and unlocks
    // sensitive actions for both browser and Mixtape Desktop.
    hub.send_all().await;
    assert!(
        hub.writer().auth.is_verified(&desktop_key),
        "send_finish must refresh the shared owner verification window"
    );
    let req = Request::post("/auth/app/confirm/start")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .header("x-mixtape-csrf", &desktop_csrf)
        .header(
            header::COOKIE,
            format!("{}={desktop_cookie}", crate::auth::COOKIE),
        )
        .body(Body::from(r#"{"action":"create_token"}"#))
        .unwrap();
    let (status, body) = call(&hub.app, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let v: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        v.get("grant").and_then(serde_json::Value::as_str).is_some(),
        "desktop confirm skips hand-off after send_finish tap: {body}"
    );
}
