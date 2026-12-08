//! Deleting memory files (single and bulk) over HTTP against a temporary git store.

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode, header};
use mixtape_fs::Sources;
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

mod serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";

fn git(dir: &Path, args: &[&str]) -> String {
    let out = Command::new("git")
        .args(args)
        .current_dir(dir)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8_lossy(&out.stdout).into_owned()
}

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

fn repo(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "-q", "-b", "main"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.com"]);
    for (rel, text) in files {
        write(&dir.join(rel), text);
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

struct Hub {
    _tmp: tempfile::TempDir,
    knowledge: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

fn hub() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            ("memory/index.md", "# Index\n"),
            (
                "memory/fact-a.md",
                "---\nname: fact-a\ndescription: First fact\nmetadata:\n  type: user\n---\nA.\n",
            ),
            (
                "memory/fact-b.md",
                "---\nname: fact-b\ndescription: Second fact\nmetadata:\n  type: feedback\n---\nB.\n",
            ),
            (
                "memory/hosts/laptop/disk.md",
                "---\nname: disk\ndescription: Laptop disk\nmetadata:\n  type: reference\n  host: laptop\n---\nNVMe.\n",
            ),
        ],
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = serve::hub(state, LOGIN);
    Hub {
        _tmp: tmp,
        knowledge,
        app,
        cookie,
        csrf,
    }
}

fn urlencode(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, String, String) {
    let res = hub.app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let location = res
        .headers()
        .get(header::LOCATION)
        .map_or_else(String::new, |v| v.to_str().unwrap().to_owned());
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    (
        status,
        location,
        String::from_utf8_lossy(&body).into_owned(),
    )
}

fn get(hub: &Hub, path: &str, signed_in: bool) -> Request<Body> {
    let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
    if signed_in {
        req = req.header(header::COOKIE, &hub.cookie);
    }
    req.body(Body::empty()).unwrap()
}

fn post(hub: &Hub, path: &str, fields: &[(&str, &str)], signed_in: bool) -> Request<Body> {
    let body: String = fields
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if signed_in {
        req = req.header(header::COOKIE, &hub.cookie);
    }
    req.body(Body::from(body)).unwrap()
}

#[tokio::test]
async fn deleting_a_single_memory_note_commits_its_removal() {
    let hub = hub();
    let (status, _, page) = send(&hub, get(&hub, "/memory/fact-a", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains("/memory/fact-a/delete"), "{page}");

    // Unauthenticated posts are refused.
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/fact-a/delete",
            &[("csrf", &hub.csrf), ("file", "memory/fact-a.md")],
            false,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert!(hub.knowledge.join("memory/fact-a.md").exists());

    // Signed-in delete removes the file in one Knowledge commit.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/memory/fact-a/delete",
            &[("csrf", &hub.csrf), ("file", "memory/fact-a.md")],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.starts_with("/memory?saved="), "{location}");
    assert!(!hub.knowledge.join("memory/fact-a.md").exists());
    assert!(hub.knowledge.join("memory/fact-b.md").exists());
    assert_eq!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
        "Delete memory fact-a in Mixtape"
    );
    assert_eq!(
        git(
            &hub.knowledge,
            &["show", "--name-only", "--format=", "HEAD"]
        )
        .trim(),
        "memory/fact-a.md"
    );
}

#[tokio::test]
async fn bulk_delete_confirms_then_removes_all_selected_in_one_commit() {
    let hub = hub();
    let (status, _, page) = send(&hub, get(&hub, "/memory?select=1", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(page.contains(r#"action="/memory/bulk""#));
    assert!(page.contains(r#"value="memory/fact-a.md""#));
    assert!(page.contains(r#"value="memory/hosts/laptop/disk.md""#));
    assert!(page.contains(r#"data-fold="memory-mixtape""#));

    // First post without confirmed=1 redirects to /memory/confirm.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/fact-a.md"),
                ("f", "memory/hosts/laptop/disk.md"),
                ("back", "/memory"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.starts_with("/memory/confirm?"), "{location}");
    assert!(hub.knowledge.join("memory/fact-a.md").exists());

    // Confirmation page lists both notes.
    let (status, _, confirm_page) = send(&hub, get(&hub, &location, true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(confirm_page.contains("Delete 2 notes?"), "{confirm_page}");
    assert!(confirm_page.contains("memory/fact-a.md"));
    assert!(confirm_page.contains("memory/hosts/laptop/disk.md"));

    // Confirmed post deletes both in one commit.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/fact-a.md"),
                ("f", "memory/hosts/laptop/disk.md"),
                ("back", "/memory"),
                ("confirmed", "1"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.starts_with("/memory?saved="), "{location}");
    assert!(!hub.knowledge.join("memory/fact-a.md").exists());
    assert!(!hub.knowledge.join("memory/hosts/laptop/disk.md").exists());
    assert!(hub.knowledge.join("memory/fact-b.md").exists());
    assert_eq!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
        "Delete 2 memory notes in Mixtape"
    );

    // Refuses index.md and files outside memory/.
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/index.md"),
                ("confirmed", "1"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(hub.knowledge.join("memory/index.md").exists());
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"])
        .trim()
        .parse()
        .unwrap()
}

/// A note git ignores has no history, so deleting it could never be undone: refused.
#[tokio::test]
async fn a_note_git_ignores_is_never_deleted() {
    let hub = hub();
    write(&hub.knowledge.join(".gitignore"), "memory/private.md\n");
    git(&hub.knowledge, &["add", ".gitignore"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "ignore"]);
    write(
        &hub.knowledge.join("memory/private.md"),
        "---\nname: private\ndescription: Kept out of git\n---\nOnly here.\n",
    );
    let (status, _, page) = send(&hub, get(&hub, "/memory/private", true)).await;
    assert_eq!(status, StatusCode::OK, "{page}");
    let before = commits(&hub.knowledge);

    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/private/delete",
            &[("csrf", &hub.csrf), ("file", "memory/private.md")],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/fact-a.md"),
                ("f", "memory/private.md"),
                ("confirmed", "1"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(hub.knowledge.join("memory/private.md").exists());
    assert!(
        hub.knowledge.join("memory/fact-a.md").exists(),
        "a bulk delete is all or nothing"
    );
    assert_eq!(commits(&hub.knowledge), before);
}

/// Without a session, without the CSRF token, or from another site, nothing is deleted.
#[tokio::test]
async fn deletes_need_a_session_csrf_and_this_origin() {
    let hub = hub();
    let one = [("csrf", hub.csrf.as_str()), ("file", "memory/fact-a.md")];
    let bulk = [
        ("csrf", hub.csrf.as_str()),
        ("action", "delete"),
        ("f", "memory/fact-a.md"),
        ("confirmed", "1"),
    ];
    let cross = |path: &str, fields: &[(&str, &str)]| {
        let mut req = post(&hub, path, fields, true);
        req.headers_mut()
            .insert(header::ORIGIN, "https://evil.test".parse().unwrap());
        req
    };
    for req in [
        post(&hub, "/memory/fact-a/delete", &one, false),
        post(&hub, "/memory/fact-a/delete", &one[1..], true),
        cross("/memory/fact-a/delete", &one),
        post(&hub, "/memory/bulk", &bulk, false),
        post(&hub, "/memory/bulk", &bulk[1..], true),
        cross("/memory/bulk", &bulk),
    ] {
        let (status, _, body) = send(&hub, req).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
    }
    assert!(hub.knowledge.join("memory/fact-a.md").exists());
}

/// Names and paths from the form or the URL can only pick a note Mixtape lists, never a
/// file elsewhere, an index, or something reached through a link.
#[tokio::test]
async fn crafted_names_and_links_delete_nothing() {
    let hub = hub();
    let outside = hub.knowledge.parent().unwrap().join("outside");
    write(
        &outside.join("secret.md"),
        "---\nname: secret\ndescription: Not Mixtape's\n---\nKeep.\n",
    );
    std::os::unix::fs::symlink(
        outside.join("secret.md"),
        hub.knowledge.join("memory/linked.md"),
    )
    .unwrap();
    std::os::unix::fs::symlink(&outside, hub.knowledge.join("memory/hosts/elsewhere")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "links"]);
    let before = commits(&hub.knowledge);

    for (path, file) in [
        ("/memory/fact-a/delete", "memory/../AGENTS.md"),
        ("/memory/fact-a/delete", "/etc/hostname"),
        ("/memory/fact-a/delete", "memory/fact-b.md"),
        ("/memory/..%2FAGENTS/delete", ""),
        ("/memory/index/delete", "memory/index.md"),
        ("/memory/linked/delete", "memory/linked.md"),
        ("/memory/secret/delete", "memory/hosts/elsewhere/secret.md"),
    ] {
        let (status, _, body) = send(
            &hub,
            post(&hub, path, &[("csrf", &hub.csrf), ("file", file)], true),
        )
        .await;
        assert!(status.is_client_error(), "{path} {file}: {status} {body}");
    }
    for f in [
        "AGENTS.md",
        "memory/../AGENTS.md",
        "/etc/hostname",
        "memory/index.md",
        "memory/linked.md",
        "memory/hosts/elsewhere/secret.md",
        "memory%2Ffact-a.md",
    ] {
        let (status, _, body) = send(
            &hub,
            post(
                &hub,
                "/memory/bulk",
                &[
                    ("csrf", &hub.csrf),
                    ("action", "delete"),
                    ("f", f),
                    ("confirmed", "1"),
                ],
                true,
            ),
        )
        .await;
        assert!(status.is_client_error(), "{f}: {status} {body}");
    }
    assert_eq!(commits(&hub.knowledge), before);
    assert!(outside.join("secret.md").exists());
    assert!(hub.knowledge.join("memory/fact-b.md").exists());
    assert!(hub.knowledge.join("AGENTS.md").exists());
    assert!(hub.knowledge.join("memory/index.md").exists());
    assert!(
        fs::symlink_metadata(hub.knowledge.join("memory/linked.md")).is_ok(),
        "the link itself stays"
    );
}

/// The confirm page lists exactly what the confirmed post then deletes, and nothing is
/// deleted before that post.
#[tokio::test]
async fn bulk_confirm_lists_exactly_what_it_deletes() {
    let hub = hub();
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/fact-b.md"),
                ("f", "memory/fact-b.md"),
                ("back", "https://evil.test/"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (_, _, page) = send(&hub, get(&hub, &location, true)).await;
    assert!(page.contains("Delete 1 note?"), "{page}");
    assert_eq!(page.matches(r#"name="f""#).count(), 1, "{page}");
    assert!(page.contains(r#"value="memory/fact-b.md""#), "{page}");
    assert!(!page.contains("evil.test"), "{page}");
    assert!(hub.knowledge.join("memory/fact-b.md").exists());
}

/// A note edited by hand since the page was opened (not committed yet) is refused, so
/// the edit isn't lost; one already gone is refused too, and nothing else is touched.
#[tokio::test]
async fn a_note_changed_underneath_is_not_deleted() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let edited = "---\nname: fact-a\ndescription: First fact\n---\nEdited by hand.\n";
    git(&hub.knowledge, &["rm", "-q", "memory/fact-b.md"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "gone by hand"]);
    fs::write(hub.knowledge.join("memory/fact-a.md"), edited).unwrap();
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/fact-a/delete",
            &[("csrf", &hub.csrf), ("file", "memory/fact-a.md")],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("uncommitted"), "{body}");
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("memory/fact-a.md")).unwrap(),
        edited
    );
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/bulk",
            &[
                ("csrf", &hub.csrf),
                ("action", "delete"),
                ("f", "memory/hosts/laptop/disk.md"),
                ("f", "memory/fact-b.md"),
                ("confirmed", "1"),
            ],
            true,
        ),
    )
    .await;
    assert!(status.is_client_error(), "{status} {body}");
    assert!(hub.knowledge.join("memory/hosts/laptop/disk.md").exists());
    assert_eq!(commits(&hub.knowledge), before + 1);
}

fn project_hub() -> (Hub, PathBuf, PathBuf) {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    let shop = home.join("Projects/shop");
    repo(&shop, &[("AGENTS.md", "# Shop\n")]);
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            ("memory/index.md", "# Index\n"),
            (
                "memory/projects/shop/deploy-checklist.md",
                "---\nname: deploy-checklist\ndescription: Shop deploy steps\nmetadata:\n  type: project\n---\nRun smoke tests first.\n",
            ),
        ],
    );
    let claude_mem = mixtape_harness::claude_project_memory(&home, &shop);
    write(
        &claude_mem.join("local-tip.md"),
        "---\nname: local-tip\ndescription: Local Claude tip\nmetadata:\n  type: feedback\n---\nAlways check staging.\n",
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![mixtape_fs::Project {
            name: mixtape_core::kernel::Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = serve::hub(state, LOGIN);
    (
        Hub {
            _tmp: tmp,
            knowledge,
            app,
            cookie,
            csrf,
        },
        shop,
        claude_mem,
    )
}

fn input_value(html: &str, name: &str) -> String {
    let needle = format!(r#"name="{name}" value=""#);
    let after = html
        .split_once(&needle)
        .unwrap_or_else(|| panic!("missing {needle} in:\n{html}"))
        .1;
    after.split_once('"').unwrap().0.to_owned()
}

/// Case A: an imported project memory note (`memory/projects/<project>/<file>.md`) supports
/// Edit, Duplicate, and Delete with CSRF and `validate_memory_rel` safety.
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn project_scoped_store_memory_supports_edit_duplicate_and_delete() {
    let (hub, _shop, _claude_mem) = project_hub();

    // Project scope list shows the imported store note and links with ?scope=shop.
    let (status, _, list_page) = send(&hub, get(&hub, "/memory?scope=shop", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        list_page.contains(r#"href="/memory/deploy-checklist?scope=shop""#),
        "{list_page}"
    );

    // Detail page shows calm detail heading, Edit, Duplicate, and Delete.
    let (status, _, detail) =
        send(&hub, get(&hub, "/memory/deploy-checklist?scope=shop", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        detail.contains(r#"<h1 class="detail-title">deploy-checklist</h1>"#),
        "{detail}"
    );
    assert!(
        detail.contains(r#"href="/memory/deploy-checklist/edit?scope=shop""#),
        "{detail}"
    );
    assert!(
        detail.contains("/memory/deploy-checklist/duplicate"),
        "{detail}"
    );
    assert!(
        detail.contains("/memory/deploy-checklist/delete"),
        "{detail}"
    );

    // Edit GET and POST commit to Knowledge and redirect back to the project-scoped detail.
    let (status, _, edit_page) = send(
        &hub,
        get(&hub, "/memory/deploy-checklist/edit?scope=shop", true),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    let base = input_value(&edit_page, "base");
    let updated = "---\nname: deploy-checklist\ndescription: Shop deploy steps\nmetadata:\n  type: project\n---\nRun smoke tests and verify metrics.\n";
    let (status, location, body) = send(
        &hub,
        post(
            &hub,
            "/memory/deploy-checklist/edit?scope=shop",
            &[("csrf", &hub.csrf), ("base", &base), ("text", updated)],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/memory/deploy-checklist?scope=shop&saved="),
        "{location}"
    );
    assert!(
        fs::read_to_string(
            hub.knowledge
                .join("memory/projects/shop/deploy-checklist.md")
        )
        .unwrap()
        .contains("verify metrics")
    );

    // Duplicate writes a sibling under memory/projects/shop/ and redirects to ?scope=shop.
    let (status, location, body) = send(
        &hub,
        post(
            &hub,
            "/memory/deploy-checklist/duplicate",
            &[
                ("csrf", &hub.csrf),
                ("file", "memory/projects/shop/deploy-checklist.md"),
                ("new_name", "deploy-checklist-v2"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/memory/deploy-checklist-v2?scope=shop&saved="),
        "{location}"
    );
    assert!(
        hub.knowledge
            .join("memory/projects/shop/deploy-checklist-v2.md")
            .exists()
    );

    // Delete requires CSRF; when valid it removes the file and redirects to /memory?scope=shop.
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/memory/deploy-checklist/delete",
            &[("file", "memory/projects/shop/deploy-checklist.md")],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    let (status, location, body) = send(
        &hub,
        post(
            &hub,
            "/memory/deploy-checklist/delete",
            &[
                ("csrf", &hub.csrf),
                ("file", "memory/projects/shop/deploy-checklist.md"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/memory?scope=shop&saved="),
        "{location}"
    );
    assert!(
        !hub.knowledge
            .join("memory/projects/shop/deploy-checklist.md")
            .exists()
    );
}

/// Case B: a local-only Claude Code per-repo note shows visual provenance (`Claude Code`)
/// and a 1-click `Import` button that imports the note and redirects to the editable page.
#[tokio::test]
async fn local_only_claude_note_shows_icon_provenance_and_one_click_import() {
    let (hub, _shop, _claude_mem) = project_hub();

    let (status, _, detail) = send(&hub, get(&hub, "/memory/local-tip?scope=shop", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(detail.contains("<dt>Source</dt>"), "{detail}");
    assert!(detail.contains("Claude Code"), "{detail}");
    assert!(detail.contains(r#"action="/import/note""#), "{detail}");
    assert!(detail.contains(r#"name="to" value="detail""#), "{detail}");
    assert!(
        detail.contains(r#"aria-label="Import local-tip""#),
        "{detail}"
    );
    assert!(!detail.contains("/memory/local-tip/edit"), "{detail}");
    assert!(!detail.contains("/memory/local-tip/delete"), "{detail}");

    let key = input_value(&detail, "key");
    let (status, location, body) = send(
        &hub,
        post(
            &hub,
            "/import/note",
            &[
                ("csrf", &hub.csrf),
                ("key", &key),
                ("scope", "shop"),
                ("to", "detail"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/memory/local-tip?scope=shop&done=notes&saved="),
        "{location}"
    );
    assert!(
        hub.knowledge
            .join("memory/projects/shop/local-tip.md")
            .exists()
    );

    // The redirected detail page is now store-backed: Edit, Duplicate, and Delete are live.
    let (status, _, imported_detail) = send(&hub, get(&hub, &location, true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        imported_detail.contains(r#"href="/memory/local-tip/edit?scope=shop""#),
        "{imported_detail}"
    );
    assert!(
        imported_detail.contains("/memory/local-tip/duplicate"),
        "{imported_detail}"
    );
    assert!(
        imported_detail.contains("/memory/local-tip/delete"),
        "{imported_detail}"
    );
    assert!(
        !imported_detail.contains(r#"action="/import/note""#),
        "{imported_detail}"
    );
}

/// Same note slug across Global, `alpha`, and `beta`: Edit, Duplicate, and Delete on `alpha`
/// never touch Global or `beta`, and omitting `file` on an ambiguous slug fails closed.
#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn same_slug_across_scopes_is_isolated_and_ambiguous_delete_fails_closed() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    let alpha = home.join("Projects/alpha");
    let beta = home.join("Projects/beta");
    repo(&alpha, &[("AGENTS.md", "# Alpha\n")]);
    repo(&beta, &[("AGENTS.md", "# Beta\n")]);
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            ("memory/index.md", "# Index\n"),
            (
                "memory/foo.md",
                "---\nname: foo\ndescription: Global foo\n---\nGlobal body.\n",
            ),
            (
                "memory/projects/alpha/foo.md",
                "---\nname: foo\ndescription: Alpha foo\n---\nAlpha body.\n",
            ),
            (
                "memory/projects/beta/foo.md",
                "---\nname: foo\ndescription: Beta foo\n---\nBeta body.\n",
            ),
        ],
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![
            mixtape_fs::Project {
                name: mixtape_core::kernel::Slug::new("alpha").unwrap(),
                root: alpha,
            },
            mixtape_fs::Project {
                name: mixtape_core::kernel::Slug::new("beta").unwrap(),
                root: beta,
            },
        ],
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let (cookie, csrf) = writer.test_session();
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = serve::hub(state, LOGIN);
    let hub = Hub {
        _tmp: tmp,
        knowledge,
        app,
        cookie,
        csrf,
    };

    // Omitting `file` on an ambiguous slug fails closed for both delete and duplicate.
    let (status, _, body) = send(
        &hub,
        post(&hub, "/memory/foo/delete", &[("csrf", &hub.csrf)], true),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("More than one note is named foo"), "{body}");
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/foo/duplicate",
            &[("csrf", &hub.csrf), ("new_name", "foo-copy")],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("More than one note is named foo"), "{body}");
    assert!(hub.knowledge.join("memory/foo.md").exists());
    assert!(hub.knowledge.join("memory/projects/alpha/foo.md").exists());
    assert!(hub.knowledge.join("memory/projects/beta/foo.md").exists());

    // Editing alpha's `foo` only modifies alpha's file.
    let (status, _, edit_page) = send(&hub, get(&hub, "/memory/foo/edit?scope=alpha", true)).await;
    assert_eq!(status, StatusCode::OK);
    let base = input_value(&edit_page, "base");
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/foo/edit?scope=alpha",
            &[
                ("csrf", &hub.csrf),
                ("base", &base),
                (
                    "text",
                    "---\nname: foo\ndescription: Alpha foo\n---\nAlpha updated.\n",
                ),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        fs::read_to_string(hub.knowledge.join("memory/projects/alpha/foo.md"))
            .unwrap()
            .contains("Alpha updated.")
    );
    assert!(
        fs::read_to_string(hub.knowledge.join("memory/foo.md"))
            .unwrap()
            .contains("Global body.")
    );
    assert!(
        fs::read_to_string(hub.knowledge.join("memory/projects/beta/foo.md"))
            .unwrap()
            .contains("Beta body.")
    );

    // Duplicating alpha's `foo` with explicit `file` only writes under alpha.
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/foo/duplicate",
            &[
                ("csrf", &hub.csrf),
                ("file", "memory/projects/alpha/foo.md"),
                ("new_name", "foo-alpha-copy"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        hub.knowledge
            .join("memory/projects/alpha/foo-alpha-copy.md")
            .exists()
    );
    assert!(!hub.knowledge.join("memory/foo-alpha-copy.md").exists());
    assert!(
        !hub.knowledge
            .join("memory/projects/beta/foo-alpha-copy.md")
            .exists()
    );

    // Deleting alpha's `foo` with explicit `file` leaves Global and beta untouched.
    let (status, _, body) = send(
        &hub,
        post(
            &hub,
            "/memory/foo/delete",
            &[
                ("csrf", &hub.csrf),
                ("file", "memory/projects/alpha/foo.md"),
            ],
            true,
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(!hub.knowledge.join("memory/projects/alpha/foo.md").exists());
    assert!(hub.knowledge.join("memory/foo.md").exists());
    assert!(hub.knowledge.join("memory/projects/beta/foo.md").exists());
}
