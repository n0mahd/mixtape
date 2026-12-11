use std::path::{Path, PathBuf};

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode, header};
use mixtape_core::release::{Manifest, Signature, SignedRelease, SourceId};
use tower::ServiceExt as _;

use super::{CRED_ID, LOGIN, ORIGIN, SendHub, add_hook, call, commit, git, write_keys};

/// A hub whose store repos have no remote at all, with a hook script (100755) and a
/// link (120000) in Knowledge, after one update was sent. Returns it, a paired
/// machine's token and the commit before the sent one.
async fn hub_without_remotes() -> (SendHub, String, String) {
    let hub = SendHub::new();
    for repo in [&hub.knowledge, &hub.public] {
        git(repo, &["remote", "remove", "origin"]);
    }
    let older = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    add_hook(&hub.knowledge, "guard", "#!/bin/sh\nexit 0\n");
    std::fs::create_dir_all(hub.knowledge.join("skills/alpha")).unwrap();
    std::fs::write(
        hub.knowledge.join("skills/alpha/SKILL.md"),
        "---\nname: alpha\n---\n",
    )
    .unwrap();
    std::os::unix::fs::symlink("alpha/SKILL.md", hub.knowledge.join("skills/alias.md")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(
        &hub.knowledge,
        &["commit", "-q", "-m", "a skill and a link"],
    );
    hub.send_all().await;
    let crate::clients::Paired { token, .. } =
        hub.writer().clients.pair("box", "me", None).unwrap();
    (hub, token, older)
}

fn source_req(path: &str, token: &str) -> Request<Body> {
    Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .body(Body::empty())
        .unwrap()
}

/// Reads `pack` into a fresh repo; returns the repo and each object's (type, id).
fn unpack(home: &Path, pack: &[u8]) -> (PathBuf, std::collections::BTreeSet<(String, String)>) {
    use std::io::Write as _;
    let dir = home.join("unpacked");
    std::fs::create_dir_all(&dir).unwrap();
    git(&dir, &["init", "-q"]);
    let mut child = std::process::Command::new("git")
        .current_dir(&dir)
        .args(["index-pack", "--stdin", "--strict"])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    child.stdin.take().unwrap().write_all(pack).unwrap();
    assert!(child.wait_with_output().unwrap().status.success());
    let listed = git(
        &dir,
        &[
            "cat-file",
            "--batch-all-objects",
            "--batch-check=%(objecttype) %(objectname)",
        ],
    );
    let objects = listed
        .lines()
        .map(|l| {
            let (t, id) = l.split_once(' ').unwrap();
            (t.to_owned(), id.to_owned())
        })
        .collect();
    (dir, objects)
}

/// The pack a machine gets for `path`, as bytes.
async fn fetched(hub: &SendHub, path: &str, token: &str) -> (StatusCode, Vec<u8>) {
    let res = hub
        .app
        .clone()
        .oneshot(source_req(path, token))
        .await
        .unwrap();
    let status = res.status();
    (
        status,
        to_bytes(res.into_body(), 64 << 20).await.unwrap().to_vec(),
    )
}

#[tokio::test]
async fn the_hub_serves_only_the_pinned_tree_with_no_history() {
    let (hub, token, older) = hub_without_remotes().await;
    let m = hub.latest_manifest();
    let k = m.source(&SourceId::Knowledge).unwrap();
    assert_eq!(k.remote, None, "no remote: machines fetch from the hub");
    assert_eq!(
        k.commit.as_str(),
        git(&hub.knowledge, &["rev-parse", "HEAD"])
    );

    let res = hub
        .app
        .clone()
        .oneshot(source_req(
            &format!("/api/source/knowledge/{}", k.commit.as_str()),
            &token,
        ))
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    assert_eq!(
        res.headers()[header::CONTENT_TYPE],
        "application/x-git-packed-objects"
    );
    let pack = to_bytes(res.into_body(), 64 << 20).await.unwrap();
    let (dir, objects) = unpack(&hub.home, &pack);
    // Trees and blobs only: no commit, so neither the pinned one nor an older one.
    assert!(
        objects.iter().all(|(t, _)| t == "tree" || t == "blob"),
        "{objects:?}"
    );
    let ids: std::collections::BTreeSet<String> = objects.into_iter().map(|(_, id)| id).collect();
    let want: std::collections::BTreeSet<String> = git(
        &hub.knowledge,
        &[
            "rev-list",
            "--objects",
            "--no-object-names",
            k.tree.as_str(),
        ],
    )
    .lines()
    .map(str::to_owned)
    .collect();
    assert_eq!(ids, want, "exactly the pinned tree");
    let has = |rev: &str| {
        std::process::Command::new("git")
            .current_dir(&dir)
            .args(["cat-file", "-e", rev])
            .status()
            .unwrap()
            .success()
    };
    assert!(!has(k.commit.as_str()) && !has(&older), "no commit at all");
}

/// A machine that holds an earlier update's tree asks for only what's new: honoured for
/// a tree a verified update pins for that source, ignored for anything else, and the
/// small pack still completes the whole pinned tree on that machine.
#[tokio::test]
async fn a_machine_holding_an_earlier_tree_gets_only_whats_new() {
    let (hub, token, _) = hub_without_remotes().await;
    let first = hub.latest_manifest();
    let old = first.source(&SourceId::Knowledge).unwrap().clone();
    let public_tree = first
        .source(&SourceId::PublicSkills)
        .unwrap()
        .tree
        .as_str()
        .to_owned();
    for i in 0..60 {
        std::fs::write(
            hub.knowledge.join(format!("skills/alpha/page-{i}.md")),
            format!("page {i} {}\n", "words ".repeat(50)),
        )
        .unwrap();
    }
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "pages"]);
    hub.send_all().await;
    let middle = hub.latest_manifest();
    let mid = middle.source(&SourceId::Knowledge).unwrap().clone();
    std::fs::write(hub.knowledge.join("AGENTS.md"), "# Rules\nOne more.\n").unwrap();
    git(&hub.knowledge, &["commit", "-q", "-am", "one line"]);
    hub.send_all().await;
    let latest = hub.latest_manifest();
    let new = latest.source(&SourceId::Knowledge).unwrap().clone();
    let path = format!("/api/source/knowledge/{}", new.commit.as_str());

    let (status, full) = fetched(&hub, &path, &token).await;
    assert_eq!(status, StatusCode::OK);
    let (status, delta) =
        fetched(&hub, &format!("{path}?have={}", mid.tree.as_str()), &token).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        delta.len() < 1500,
        "a one-line change: {} bytes",
        delta.len()
    );
    assert!(
        delta.len() * 5 < full.len(),
        "{} vs {}",
        delta.len(),
        full.len()
    );

    // Not pinned for this source, not a tree at all, not an id: the whole tree.
    // A tree the repo holds (a folder's) that no update pins.
    let unpinned = git(&hub.knowledge, &["rev-parse", "HEAD:skills"]);
    for have in [
        unpinned.as_str(),
        public_tree.as_str(),
        new.commit.as_str(),
        "HEAD",
        "../x",
        &"0".repeat(40),
    ] {
        let (status, got) = fetched(&hub, &format!("{path}?have={have}"), &token).await;
        assert_eq!(status, StatusCode::OK, "{have}");
        assert_eq!(got, full, "{have} is ignored");
    }

    // The small pack completes the tree on a copy that holds the earlier one.
    let copy_dir = hub.home.join("machine-copy");
    let (_, old_pack) = fetched(
        &hub,
        &format!("/api/source/knowledge/{}", mid.commit.as_str()),
        &token,
    )
    .await;
    let (mid_tree, new_tree, small) = (
        mid.tree.as_str().to_owned(),
        new.tree.as_str().to_owned(),
        delta.clone(),
    );
    tokio::task::spawn_blocking(move || {
        let copy = mixtape_git::Repo::init_or_open(&copy_dir).unwrap();
        let limits = mixtape_git::TreeLimits::DEFAULT;
        copy.import_verified_pack(&mut &old_pack[..], &mid_tree, 1 << 26, limits)
            .unwrap();
        copy.import_verified_pack_onto(&mut &small[..], &new_tree, 1 << 26, limits)
            .unwrap();
        assert!(copy.has_tree(&new_tree));
    })
    .await
    .unwrap();
    // An older pinned tree works too, with a larger difference.
    let (status, from_old) =
        fetched(&hub, &format!("{path}?have={}", old.tree.as_str()), &token).await;
    assert_eq!(status, StatusCode::OK);
    assert!(from_old.len() > delta.len() && from_old.len() < full.len());
}

/// Machines fetching one update together get the same bytes, made once; a token that is
/// unpaired meanwhile gets nothing, kept bytes or not.
#[tokio::test]
async fn machines_fetching_together_share_one_pack_and_each_token_is_checked() {
    let (hub, token, _) = hub_without_remotes().await;
    let pinned = hub.latest_manifest().sources[0].commit.as_str().to_owned();
    let path = format!("/api/source/knowledge/{pinned}");
    let mut fetches = tokio::task::JoinSet::new();
    for _ in 0..8 {
        let (app, req) = (hub.app.clone(), source_req(&path, &token));
        fetches.spawn(async move {
            let res = app.oneshot(req).await.unwrap();
            let status = res.status();
            (
                status,
                to_bytes(res.into_body(), 64 << 20).await.unwrap().to_vec(),
            )
        });
    }
    let got = fetches.join_all().await;
    let (status, first) = &got[0];
    assert_eq!(*status, StatusCode::OK);
    assert_ne!(first.as_slice(), &[] as &[u8]);
    for (status, bytes) in &got {
        assert_eq!(*status, StatusCode::OK);
        assert_eq!(bytes, first, "byte-identical");
    }
    let crate::clients::Paired {
        token: other, id, ..
    } = hub.writer().clients.pair("laptop", "me", None).unwrap();
    assert_eq!(
        fetched(&hub, &path, &other).await,
        (StatusCode::OK, first.clone())
    );
    hub.writer().clients.remove(&id).unwrap();
    let (status, body) = fetched(&hub, &path, &other).await;
    assert_eq!(
        status,
        StatusCode::UNAUTHORIZED,
        "{}",
        String::from_utf8_lossy(&body)
    );
    let (status, _) = fetched(&hub, &format!("{path}?have={pinned}"), &"0".repeat(64)).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    // A commit no update pins is still a 404 with a kept pack around.
    let (status, _) = fetched(
        &hub,
        &format!("/api/source/knowledge/{}", "1".repeat(40)),
        &token,
    )
    .await;
    assert_eq!(status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn the_hub_refuses_what_no_update_pins_and_wrong_auth() {
    let (hub, token, older) = hub_without_remotes().await;
    let pinned = hub.latest_manifest().sources[0].commit.as_str().to_owned();
    commit(&hub.knowledge, "later.md");
    let later = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    for (path, why) in [
        (format!("/api/source/knowledge/{older}"), "an older commit"),
        (
            format!("/api/source/knowledge/{later}"),
            "a commit not sent",
        ),
        (
            format!("/api/source/public-skills/{pinned}"),
            "another source's commit",
        ),
        (format!("/api/source/project-shop/{pinned}"), "a project"),
        (format!("/api/source/elsewhere/{pinned}"), "no such source"),
        ("/api/source/knowledge/HEAD".to_owned(), "not an id"),
        (
            format!("/api/source/knowledge/{}", pinned.to_uppercase()),
            "not lowercase",
        ),
    ] {
        let (status, body) = call(&hub.app, source_req(&path, &token)).await;
        assert_eq!(status, StatusCode::NOT_FOUND, "{why}: {body}");
    }

    let valid_path = format!("/api/source/knowledge/{pinned}");

    // Missing Authorization header -> 401.
    let unauth = Request::get(&valid_path)
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    assert_eq!(call(&hub.app, unauth).await.0, StatusCode::UNAUTHORIZED);

    // Unknown token -> 401.
    let (status, _) = call(&hub.app, source_req(&valid_path, &"0".repeat(64))).await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);

    // CLI admin token -> 401 (never accepted on machine source endpoint).
    let (_, cli_token) = hub.writer().tokens.create("admin").unwrap();
    let (status, _) = call(&hub.app, source_req(&valid_path, &cli_token)).await;
    assert_eq!(
        status,
        StatusCode::UNAUTHORIZED,
        "CLI admin token must be refused"
    );

    // MCP gateway token -> 401 (never accepted on machine source endpoint).
    let gw_token = hub
        .state
        .gateway
        .as_ref()
        .unwrap()
        .tokens
        .issue("client-id", "box", "me")
        .unwrap();
    let (status, _) = call(&hub.app, source_req(&valid_path, &gw_token)).await;
    assert_eq!(
        status,
        StatusCode::UNAUTHORIZED,
        "gateway token must be refused"
    );

    // Missing Tailscale login -> 403.
    let no_login = Request::get(&valid_path)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .body(Body::empty())
        .unwrap();
    assert_eq!(call(&hub.app, no_login).await.0, StatusCode::FORBIDDEN);

    // Valid machine token + Tailscale login -> 200.
    let (status, body) = call(&hub.app, source_req(&valid_path, &token)).await;
    assert_eq!(status, StatusCode::OK, "{body}");

    // After unpairing the machine, its token is rejected.
    hub.writer().clients.remove_machine("box").unwrap();
    let (status, _) = call(&hub.app, source_req(&valid_path, &token)).await;
    assert_eq!(
        status,
        StatusCode::UNAUTHORIZED,
        "unpaired machine token must be refused"
    );
}

#[tokio::test]
async fn the_hub_refuses_unverified_releases_unsafe_trees_and_excess_concurrency() {
    let (hub, token, _) = hub_without_remotes().await;

    // 1. An unsigned / forged release file written directly into state/releases/ must
    //    NEVER authorise serving its commit.
    commit(&hub.knowledge, "unverified.md");
    let forged_commit = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    let forged_tree = git(&hub.knowledge, &["rev-parse", "HEAD^{tree}"]);
    let forged_manifest = Manifest {
        format: mixtape_core::release::FORMAT,
        number: 99,
        created: 0,
        hub: ORIGIN.to_owned(),
        sources: vec![mixtape_core::release::Source {
            id: SourceId::Knowledge,
            remote: None,
            commit: mixtape_core::release::CommitId::new(forged_commit.clone()).unwrap(),
            tree: mixtape_core::kernel::TreeHash::new(forged_tree).unwrap(),
        }],
        owner_keys: hub.writer().signer.owner_keys(),
        projects: Vec::new(),
        delegations_not_before: None,
        client_builds: std::collections::BTreeMap::new(),
    };
    let forged_signed = SignedRelease::owner(
        99,
        mixtape_signer::b64url(&serde_json::to_vec(&forged_manifest).unwrap()),
        Signature {
            credential_id: mixtape_signer::b64url(CRED_ID),
            authenticator_data: mixtape_signer::b64url(&[0u8; 37]),
            client_data_json: mixtape_signer::b64url(b"{}"),
            signature: mixtape_signer::b64url(&[0u8; 64]),
        },
    );
    let forged_path = hub.writer().state_dir.join("releases/00000099.json");
    std::fs::write(
        &forged_path,
        serde_json::to_vec_pretty(&forged_signed).unwrap(),
    )
    .unwrap();
    let (status, body) = call(
        &hub.app,
        source_req(&format!("/api/source/knowledge/{forged_commit}"), &token),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::NOT_FOUND,
        "forged release must not be served: {body}"
    );
    let _ = std::fs::remove_file(&forged_path);

    // 2. A pinned tree containing an escaping symlink is refused with 422.
    std::os::unix::fs::symlink("/etc/passwd", hub.knowledge.join("skills/escape.md")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "escaping symlink"]);
    let unsafe_commit = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    hub.send_all().await;
    let (status, body) = call(
        &hub.app,
        source_req(&format!("/api/source/knowledge/{unsafe_commit}"), &token),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::UNPROCESSABLE_ENTITY,
        "unsafe tree must be refused: {body}"
    );

    // 3. Concurrency cap: exhausting all permits yields 503 Service Unavailable.
    std::fs::remove_file(hub.knowledge.join("skills/escape.md")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "clean again"]);
    let clean_commit = git(&hub.knowledge, &["rev-parse", "HEAD"]);
    hub.send_all().await;

    let mut permits = Vec::new();
    for _ in 0..crate::trees::MAX_CONCURRENT_PACKS {
        permits.push(
            std::sync::Arc::clone(&hub.state.tree_packs)
                .try_acquire_owned()
                .unwrap(),
        );
    }
    let (status, body) = call(
        &hub.app,
        source_req(&format!("/api/source/knowledge/{clean_commit}"), &token),
    )
    .await;
    assert_eq!(
        status,
        StatusCode::SERVICE_UNAVAILABLE,
        "saturated hub returns 503: {body}"
    );
    drop(permits);
    let (status, body) = call(
        &hub.app,
        source_req(&format!("/api/source/knowledge/{clean_commit}"), &token),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "recovers once permit freed: {body}");
}

/// mxtp itself, over real HTTP, on a machine that has no remote and no git
/// credentials for one: everything comes from the hub, copies stay read-only, and a
/// second run asks for nothing.
#[tokio::test]
async fn a_machine_with_no_remote_applies_an_update_from_the_hub() {
    use std::sync::Arc;
    use std::sync::atomic::{AtomicUsize, Ordering};
    let (hub, token, _) = hub_without_remotes().await;
    let asked = Arc::new(AtomicUsize::new(0));
    let counter = Arc::clone(&asked);
    // `tailscale serve` adds the login header in front of the hub.
    let app = hub.app.clone().layer(axum::middleware::map_request(
        move |mut req: axum::extract::Request| {
            let counter = Arc::clone(&counter);
            async move {
                if req.uri().path().starts_with("/api/source/") {
                    counter.fetch_add(1, Ordering::SeqCst);
                }
                req.headers_mut()
                    .insert("tailscale-user-login", LOGIN.parse().unwrap());
                req
            }
        },
    ));
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });

    let machine = hub.home.join("box");
    std::fs::create_dir_all(machine.join(".claude")).unwrap();
    let paths = mixtape_client::config::Paths::new(&machine);
    let config = mixtape_client::config::Config {
        hub: ORIGIN.into(),
        client_id: "c1".into(),
        token: token.clone(),
        machine: "box".into(),
        adopt: Vec::new(),
        project_roots: Vec::new(),
        memory_store: None,
        cookies: mixtape_client::config::CookiesConfig::default(),
        artifacts: mixtape_client::config::ArtifactsConfig::default(),
        board_remote_actions: false,
    };
    let state = mixtape_client::config::State {
        owner_keys: hub.writer().signer.owner_keys(),
        ..mixtape_client::config::State::default()
    };
    let release = hub.writer().releases.latest().unwrap();
    let trees = mixtape_client::http::HubTrees {
        hub: format!("http://{addr}"),
        token,
    };
    let run = move |state: mixtape_client::config::State| {
        let (paths, config, release, trees) = (
            paths.clone(),
            config.clone(),
            release.clone(),
            trees.clone(),
        );
        tokio::task::spawn_blocking(move || {
            mixtape_client::pass::run(
                &paths,
                &config,
                &state,
                mixtape_client::pass::Fetched::Release(Box::new(release)),
                &trees,
                false,
                1,
            )
        })
    };
    let pass = run(state).await.unwrap();
    assert!(!pass.failed, "{:?}", pass.problems);
    assert_eq!(
        asked.load(Ordering::SeqCst),
        2,
        "knowledge and public skills"
    );
    let copy = machine.join(".local/share/mixtape/sources/knowledge");
    assert_eq!(
        std::fs::read_link(machine.join(".claude/skills/alpha")).unwrap(),
        copy.join("skills/alpha")
    );
    let settings = std::fs::read_to_string(machine.join(".claude/settings.json")).unwrap();
    assert!(settings.contains("mixtape:guard"), "{settings}");
    let modes = git(
        &copy,
        &["ls-files", "-s", "hooks/guard/run.sh", "skills/alias.md"],
    );
    let modes: Vec<&str> = modes
        .lines()
        .map(|l| l.split(' ').next().unwrap())
        .collect();
    assert_eq!(modes, ["100755", "120000"]);
    assert_eq!(git(&copy, &["remote"]), "", "the copy has no remote");
    assert_eq!(git(&copy, &["status", "--porcelain"]), "");

    let again = run(pass.state).await.unwrap();
    assert!(!again.failed, "{:?}", again.problems);
    assert_eq!(
        asked.load(Ordering::SeqCst),
        2,
        "an idle run downloads nothing"
    );
}

/// Regression for HIGH-1: a hub whose only releases are full-delegated (no owner-signed
/// release ever existed) still serves pinned tree packs so newly paired machines sync on
/// Update 1, and keeps serving them after a backup passkey is added while refusing once
/// the signing passkey is removed.
#[tokio::test]
async fn a_hub_with_only_delegated_updates_serves_pinned_trees() {
    let hub = SendHub::new();
    std::fs::create_dir_all(hub.knowledge.join("skills/notes")).unwrap();
    std::fs::write(
        hub.knowledge.join("skills/notes/SKILL.md"),
        "---\nname: notes\ndescription: Takes notes\n---\n# Notes\n",
    )
    .unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "seed"]);
    let head = git(&hub.knowledge, &["rev-parse", "HEAD"]);

    // Turn on full-scope background sync without ever signing an owner release.
    hub.unlock().await;
    assert_eq!(hub.writer().releases.numbers(), vec![1]);
    assert!(hub.writer().releases.latest_owner().is_none());

    let token = hub
        .writer()
        .clients
        .pair("laptop", "me", None)
        .unwrap()
        .token;
    let path = format!("/api/source/knowledge/{head}");
    let (status, body) = call(&hub.app, source_req(&path, &token)).await;
    assert_eq!(status, StatusCode::OK, "Update 1 delegated tree served");
    assert_ne!(body, "");

    // Adding a backup passkey keeps serving the existing delegated tree.
    let state_dir = hub.writer().state_dir.clone();
    write_keys(
        &state_dir,
        &[("Laptop", 7, CRED_ID), ("Phone", 9, b"phone-key")],
    );
    let reopened = crate::Writer::open(ORIGIN, &state_dir, std::time::Duration::ZERO).unwrap();
    let keys_with_backup = reopened.signer.owner_keys();
    let hub_info = mixtape_verify::Hub {
        origin: ORIGIN,
        rp_id: "hub.test",
    };
    assert!(
        crate::trees::pinned_tree(
            &reopened.releases,
            &keys_with_backup,
            &hub_info,
            &SourceId::Knowledge,
            &head,
        )
        .is_some(),
        "adding a backup passkey keeps serving the delegated release's tree"
    );

    // Removing the passkey that signed the delegation refuses its tree immediately.
    write_keys(&state_dir, &[("Phone", 9, b"phone-key")]);
    let reopened = crate::Writer::open(ORIGIN, &state_dir, std::time::Duration::ZERO).unwrap();
    let keys_without_signer = reopened.signer.owner_keys();
    assert!(
        crate::trees::pinned_tree(
            &reopened.releases,
            &keys_without_signer,
            &hub_info,
            &SourceId::Knowledge,
            &head,
        )
        .is_none(),
        "removing the signing passkey stops serving its delegated tree"
    );
}
