//! The skill library over HTTP: real temporary git repos and a signed-in hub.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::kernel::Slug;
use mixtape_fs::{Project, Sources};
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

use crate::common;
use crate::common::git_trim as git;
use crate::serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const COOKIE: &str = "__Host-mixtape";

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
    if dir.join("skills/pdf/scripts/run.sh").exists() {
        fs::set_permissions(
            dir.join("skills/pdf/scripts/run.sh"),
            fs::Permissions::from_mode(0o755),
        )
        .unwrap();
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"]).parse().unwrap()
}

struct Hub {
    _tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
    shop: PathBuf,
    global_lock: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

const SHOP_LOCK: &str = r#"{
  "version": 1,
  "skills": {
    "stock": {
      "source": "acme/shop-tools",
      "sourceType": "github",
      "computedHash": "0000000000000000000000000000000000000000000000000000000000000000"
    }
  }
}
"#;

fn hub() -> Hub {
    hub_with(false)
}

/// `applied`: the hub's own machine has applied an update with everything saved.
fn hub_with(applied: bool) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            (
                "skills/pdf/SKILL.md",
                "---\nname: pdf\ndescription: Reads PDFs\n---\n# PDF\n",
            ),
            ("skills/pdf/scripts/run.sh", "echo <b>hi</b>\n"),
            (
                "skills/pdf/references/notes.md",
                "# Notes\n<script>alert(1)</script>\n",
            ),
            (
                "skills/keep/SKILL.md",
                "---\ndescription: Keeps things\n---\nBody\n",
            ),
            ("skills/a/SKILL.md", "---\ndescription: A\n---\n"),
            ("skills/b/SKILL.md", "---\ndescription: B\n---\n"),
            ("skills/c/SKILL.md", "---\ndescription: C\n---\n"),
            (
                "mixtape/placements.toml",
                "[global.pdf]\noff = [\"codex\"]\n",
            ),
        ],
    );
    // The skills CLI's global lock, kept inside the knowledge repo for this hub, with a
    // tracked record for pdf (its tree SHA as GitHub would report it).
    let tree = git(&knowledge, &["rev-parse", "HEAD:skills/pdf"]);
    let global_lock = knowledge.join("agents/.skill-lock.json");
    write(
        &global_lock,
        &format!(
            "{{\n  \"version\": 3,\n  \"skills\": {{\n    \"pdf\": {{\n      \"source\": \"acme/tools\",\n      \"sourceType\": \"github\",\n      \"sourceUrl\": \"https://github.com/acme/tools.git\",\n      \"skillPath\": \"skills/pdf/SKILL.md\",\n      \"skillFolderHash\": \"{tree}\",\n      \"installedAt\": \"2026-01-01T00:00:00.000Z\",\n      \"updatedAt\": \"2026-01-01T00:00:00.000Z\"\n    }}\n  }},\n  \"dismissed\": {{}}\n}}"
        ),
    );
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "lock"]);
    let shop = home.join("Projects/shop");
    repo(
        &shop,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".agents/skills/stock/SKILL.md",
                "---\ndescription: Count stock\n---\nBody\n",
            ),
            ("skills-lock.json", SHOP_LOCK),
        ],
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
    };
    if applied {
        common::applied_update(&home.join("state"), &knowledge, ORIGIN, "test-hub");
    }
    let writer = Writer::open(
        ORIGIN,
        &home.join("state"),
        std::time::Duration::from_mins(30),
    )
    .unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer))
        .with_github_stand_in("http://127.0.0.1:9", global_lock.clone());
    let app = serve::hub(state, LOGIN);
    Hub {
        _tmp: tmp,
        home,
        knowledge,
        shop,
        global_lock,
        app,
        cookie,
        csrf,
    }
}

struct Got {
    status: StatusCode,
    location: String,
    body: String,
}

async fn send(hub: &Hub, req: Request<Body>) -> Got {
    let res = hub.app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let location = res
        .headers()
        .get(header::LOCATION)
        .map_or_else(String::new, |v| v.to_str().unwrap().to_owned());
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    Got {
        status,
        location,
        body: String::from_utf8_lossy(&body).into_owned(),
    }
}

fn enc(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

async fn get(hub: &Hub, path: &str) -> Got {
    let req = Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .body(Body::empty())
        .unwrap();
    send(hub, req).await
}

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> Got {
    post_with(hub, path, fields, &hub.csrf, false).await
}

async fn post_with(hub: &Hub, path: &str, fields: &[(&str, &str)], csrf: &str, json: bool) -> Got {
    let mut body: Vec<String> = vec![format!("csrf={}", enc(csrf))];
    body.extend(fields.iter().map(|(k, v)| format!("{k}={}", enc(v))));
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if json {
        req = req.header(header::ACCEPT, "application/json");
    }
    send(hub, req.body(Body::from(body.join("&"))).unwrap()).await
}

fn placements(hub: &Hub) -> String {
    fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap_or_default()
}

#[tokio::test]
async fn a_new_skill_is_written_committed_and_opened() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let page = get(&hub, "/skills/new").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(page.body.contains("name=\"description\""));
    let got = post(
        &hub,
        "/skills/new",
        &[
            ("name", "tidy-notes"),
            ("description", "Tidies notes: \"fast\""),
            ("where", "global"),
        ],
    )
    .await;
    assert_eq!(got.status, StatusCode::SEE_OTHER, "{}", got.body);
    assert!(
        got.location
            .starts_with("/skills/private/tidy-notes?saved="),
        "{}",
        got.location
    );
    let text = fs::read_to_string(hub.knowledge.join("skills/tidy-notes/SKILL.md")).unwrap();
    assert!(
        text.starts_with(
            "---\nname: tidy-notes\ndescription: \"Tidies notes: \\\"fast\\\"\"\n---\n"
        )
    );
    assert_eq!(commits(&hub.knowledge), before + 1);
    assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");
    let opened = get(&hub, "/skills/private/tidy-notes").await;
    assert_eq!(opened.status, StatusCode::OK);
    assert!(opened.body.contains("Tidies notes"));

    // In this project.
    let got = post(
        &hub,
        "/skills/new",
        &[
            ("name", "ship"),
            ("description", "Ships"),
            ("where", "shop"),
        ],
    )
    .await;
    assert_eq!(got.status, StatusCode::SEE_OTHER, "{}", got.body);
    assert!(hub.shop.join(".agents/skills/ship/SKILL.md").exists());
}

#[tokio::test]
async fn bad_or_taken_names_are_refused_and_nothing_changes() {
    let hub = hub();
    // A harness's own folder holds this name.
    write(
        &hub.home.join(".claude/skills/handmade/SKILL.md"),
        "---\ndescription: mine\n---\n",
    );
    let before = commits(&hub.knowledge);
    for (name, why) in [
        ("Bad Name", "lowercase letters"),
        ("../evil", "lowercase letters"),
        ("pdf", "already exists"),
        ("stock", "already exists"),
        ("handmade", "already exists"),
    ] {
        let got = post(
            &hub,
            "/skills/new",
            &[("name", name), ("description", "x"), ("where", "global")],
        )
        .await;
        assert_eq!(got.status, StatusCode::CONFLICT, "{name}");
        assert!(got.body.contains(why), "{name}: {}", got.body);
    }
    let empty = post(
        &hub,
        "/skills/new",
        &[("name", "fine"), ("description", "  "), ("where", "global")],
    )
    .await;
    assert_eq!(empty.status, StatusCode::CONFLICT);
    let json = post_with(
        &hub,
        "/skills/new",
        &[("name", "pdf"), ("description", "x"), ("where", "global")],
        &hub.csrf,
        true,
    )
    .await;
    assert_eq!(json.status, StatusCode::CONFLICT);
    assert!(json.body.starts_with("{\"error\":"), "{}", json.body);
    let stale = post_with(
        &hub,
        "/skills/new",
        &[("name", "fine"), ("description", "x"), ("where", "global")],
        "wrong",
        false,
    )
    .await;
    assert_eq!(stale.status, StatusCode::FORBIDDEN);
    assert_eq!(commits(&hub.knowledge), before);
    assert!(!hub.knowledge.join("skills/fine").exists());
}

#[tokio::test]
async fn deleting_asks_first_then_removes_folder_and_entry_in_one_commit() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let ask = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "delete"),
            ("s", "private/pdf"),
            ("back", "/skills"),
        ],
    )
    .await;
    assert_eq!(ask.status, StatusCode::SEE_OTHER);
    assert!(
        ask.location.starts_with("/skills/confirm?"),
        "{}",
        ask.location
    );
    assert!(!ask.location.contains("csrf"));
    let page = get(&hub, &ask.location).await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(page.body.contains("Delete 1 skill?"), "{}", page.body);
    assert!(page.body.contains("Knowledge/skills/pdf"));
    assert!(page.body.contains("git can undo"));
    assert!(
        hub.knowledge.join("skills/pdf").exists(),
        "asking changed nothing"
    );

    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "delete"),
            ("s", "private/pdf"),
            ("back", "/skills"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert!(
        done.location.starts_with("/skills?saved="),
        "{}",
        done.location
    );
    assert!(!hub.knowledge.join("skills/pdf").exists());
    assert!(!placements(&hub).contains("pdf"), "{}", placements(&hub));
    let lock = fs::read_to_string(&hub.global_lock).unwrap();
    assert!(!lock.contains("\"pdf\""), "{lock}");
    assert_eq!(commits(&hub.knowledge), before + 1);
    assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");
    let changed = git(
        &hub.knowledge,
        &["show", "--name-only", "--format=%s", "HEAD"],
    );
    assert!(changed.starts_with("Delete pdf in Mixtape"), "{changed}");
    assert!(changed.contains("mixtape/placements.toml"));
    assert!(changed.contains("skills/pdf/SKILL.md"));
}

#[tokio::test]
async fn a_bulk_delete_is_one_commit() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "delete"),
            ("s", "private/a"),
            ("s", "private/b"),
            ("s", "private/c"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    for n in ["a", "b", "c"] {
        assert!(!hub.knowledge.join("skills").join(n).exists());
    }
    assert_eq!(commits(&hub.knowledge), before + 1);
}

#[tokio::test]
async fn moving_to_a_project_commits_both_and_carries_switches_and_lock_record() {
    let hub = hub();
    let (k0, s0) = (commits(&hub.knowledge), commits(&hub.shop));
    let page = get(
        &hub,
        "/skills/confirm?action=move&s=private%2Fpdf&to=shop&back=%2Fskills",
    )
    .await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(page.body.contains("Move 1 skill to shop?"), "{}", page.body);
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("s", "private/pdf"),
            ("to", "shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert!(!hub.knowledge.join("skills/pdf").exists());
    assert!(hub.shop.join(".agents/skills/pdf/SKILL.md").exists());
    // Scripts stay runnable.
    let staged = git(
        &hub.shop,
        &["ls-files", "-s", ".agents/skills/pdf/scripts/run.sh"],
    );
    assert!(staged.starts_with("100755"), "{staged}");
    assert_eq!(commits(&hub.knowledge), k0 + 1);
    assert_eq!(commits(&hub.shop), s0 + 1);
    // Switches: the global entry became the project's.
    let p = placements(&hub);
    assert!(p.contains("[project.shop.pdf]"), "{p}");
    assert!(!p.contains("[global.pdf]"), "{p}");
    // The lock record moved, as the project lock keeps it.
    let global = fs::read_to_string(&hub.global_lock).unwrap();
    assert!(!global.contains("\"pdf\""), "{global}");
    let project = fs::read_to_string(hub.shop.join("skills-lock.json")).unwrap();
    assert!(project.contains("\"pdf\""), "{project}");
    assert!(project.contains("\"computedHash\""), "{project}");
    assert!(project.ends_with("}\n"));
    assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");
    assert_eq!(git(&hub.shop, &["status", "--porcelain"]), "");
}

#[tokio::test]
async fn moving_to_global_commits_both_and_carries_the_lock_record() {
    let hub = hub();
    let (k0, s0) = (commits(&hub.knowledge), commits(&hub.shop));
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("s", "shop/stock"),
            ("to", "private"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert!(hub.knowledge.join("skills/stock/SKILL.md").exists());
    assert!(!hub.shop.join(".agents/skills/stock").exists());
    assert_eq!(commits(&hub.knowledge), k0 + 1);
    assert_eq!(commits(&hub.shop), s0 + 1);
    let project = fs::read_to_string(hub.shop.join("skills-lock.json")).unwrap();
    assert!(!project.contains("stock"), "{project}");
    let global = fs::read_to_string(&hub.global_lock).unwrap();
    assert!(global.contains("\"stock\""), "{global}");
    assert!(
        global.contains("https://github.com/acme/shop-tools.git"),
        "{global}"
    );
    assert!(
        !global.ends_with('\n'),
        "the global lock keeps its formatting"
    );
}

#[tokio::test]
async fn a_lock_outside_git_is_left_alone_and_the_confirmation_says_so() {
    let hub = hub();
    let outside = hub.home.join(".agents/.skill-lock.json");
    write(
        &outside,
        "{\n  \"version\": 3,\n  \"skills\": {\n    \"keep\": {\"source\": \"acme/x\", \"sourceType\": \"github\", \"sourceUrl\": \"https://github.com/acme/x.git\", \"skillFolderHash\": \"\"}\n  },\n  \"dismissed\": {}\n}",
    );
    let sources = Sources {
        home: hub.home.clone(),
        knowledge: hub.knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: hub.shop.clone(),
        }],
    };
    let writer = Writer::open(
        ORIGIN,
        &hub.home.join("state2"),
        std::time::Duration::from_mins(30),
    )
    .unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let app = serve::hub(
        AppState::new(sources, "test-hub", Vec::new(), Some(writer))
            .with_github_stand_in("http://127.0.0.1:9", outside.clone()),
        LOGIN,
    );
    let hub2 = Hub {
        _tmp: tempfile::tempdir().unwrap(),
        home: hub.home.clone(),
        knowledge: hub.knowledge.clone(),
        shop: hub.shop.clone(),
        global_lock: outside.clone(),
        app,
        cookie,
        csrf,
    };
    let page = get(
        &hub2,
        "/skills/confirm?action=move&s=private%2Fkeep&to=shop&back=%2Fskills",
    )
    .await;
    assert!(
        page.body
            .contains("isn&#39;t in a repo Mixtape commits, so Mixtape changes neither lock"),
        "{}",
        page.body
    );
    let list = get(&hub2, "/skills").await;
    assert!(
        list.body.contains("From acme/x"),
        "the list groups by source"
    );
    let before = fs::read_to_string(&outside).unwrap();
    let done = post(
        &hub2,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("s", "private/keep"),
            ("to", "shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert_eq!(fs::read_to_string(&outside).unwrap(), before);
    assert!(hub.shop.join(".agents/skills/keep").exists());
}

#[tokio::test]
async fn a_taken_destination_refuses_the_move() {
    let hub = hub();
    write(
        &hub.shop.join(".agents/skills/keep/SKILL.md"),
        "---\ndescription: theirs\n---\n",
    );
    git(&hub.shop, &["add", "-A"]);
    git(&hub.shop, &["commit", "-q", "-m", "theirs"]);
    let (k0, s0) = (commits(&hub.knowledge), commits(&hub.shop));
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("s", "private/keep"),
            ("to", "shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::CONFLICT);
    assert!(done.body.contains("already exists"), "{}", done.body);
    assert!(hub.knowledge.join("skills/keep").exists());
    assert_eq!(
        fs::read_to_string(hub.shop.join(".agents/skills/keep/SKILL.md")).unwrap(),
        "---\ndescription: theirs\n---\n"
    );
    assert_eq!((commits(&hub.knowledge), commits(&hub.shop)), (k0, s0));
}

#[tokio::test]
async fn uncommitted_edits_refuse_the_change_and_nothing_changes() {
    let hub = hub();
    let edited = hub.knowledge.join("skills/keep/SKILL.md");
    fs::write(&edited, "my edit\n").unwrap();
    let before = commits(&hub.knowledge);
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "delete"),
            ("s", "private/keep"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::CONFLICT);
    assert!(done.body.contains("uncommitted"), "{}", done.body);
    assert_eq!(fs::read_to_string(&edited).unwrap(), "my edit\n");
    assert_eq!(commits(&hub.knowledge), before);
    let moved = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("s", "private/keep"),
            ("to", "shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(moved.status, StatusCode::CONFLICT);
    assert!(!hub.shop.join(".agents/skills/keep").exists());
}

#[tokio::test]
async fn switching_many_asks_first_and_is_one_commit() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    // Turning several off asks first.
    let ask = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "off"),
            ("s", "private/a"),
            ("s", "private/b"),
            ("agent", "codex"),
        ],
    )
    .await;
    assert_eq!(ask.status, StatusCode::SEE_OTHER);
    assert!(
        ask.location.starts_with("/skills/confirm?action=off"),
        "{}",
        ask.location
    );
    let page = get(&hub, &ask.location).await;
    assert!(
        page.body.contains("Turn 2 skills off for Codex?"),
        "{}",
        page.body
    );
    // Confirmed, the switch goes through set_agents as one commit.
    let off = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "off"),
            ("s", "private/a"),
            ("s", "private/b"),
            ("agent", "codex"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(off.status, StatusCode::SEE_OTHER, "{}", off.body);
    let p = placements(&hub);
    assert!(p.contains("[global.a]") && p.contains("[global.b]"), "{p}");
    assert_eq!(commits(&hub.knowledge), before + 1);
    // Turning on needs no confirmation and puts them back, again as one commit.
    let on = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "on"),
            ("s", "private/a"),
            ("s", "private/b"),
            ("agent", "codex"),
        ],
    )
    .await;
    assert_eq!(on.status, StatusCode::SEE_OTHER, "{}", on.body);
    assert!(
        !placements(&hub).contains("[global.a]"),
        "{}",
        placements(&hub)
    );
    assert_eq!(commits(&hub.knowledge), before + 2);
    let before = commits(&hub.knowledge);
    let bad_agent = post(
        &hub,
        "/skills/bulk",
        &[("action", "on"), ("s", "private/a"), ("agent", "t3")],
    )
    .await;
    assert_eq!(bad_agent.status, StatusCode::BAD_REQUEST);
    let stale = post_with(
        &hub,
        "/skills/bulk",
        &[("action", "on"), ("s", "private/a")],
        "wrong",
        false,
    )
    .await;
    assert_eq!(stale.status, StatusCode::FORBIDDEN);
    let unknown = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "delete"),
            ("s", "private/nope"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(unknown.status, StatusCode::CONFLICT);
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn the_page_script_gets_json_answers() {
    let hub = hub();
    let ask = post_with(
        &hub,
        "/skills/bulk",
        &[("action", "delete"), ("s", "private/a")],
        &hub.csrf,
        true,
    )
    .await;
    assert_eq!(ask.status, StatusCode::OK);
    assert!(
        ask.body.contains("\"next\":\"/skills/confirm?"),
        "{}",
        ask.body
    );
    let done = post_with(
        &hub,
        "/skills/bulk",
        &[("action", "delete"), ("s", "private/a"), ("confirmed", "1")],
        &hub.csrf,
        true,
    )
    .await;
    assert_eq!(done.status, StatusCode::OK);
    // No save asks the page to send (decision 0108): background sync does, once it is on.
    assert!(
        done.body.contains("\"ok\":true") && done.body.contains("\"send\":false"),
        "{}",
        done.body
    );
}

#[tokio::test]
async fn the_file_viewer_shows_only_listed_files_escaped() {
    let hub = hub();
    write(&hub.knowledge.join("skills/pdf/.secret"), "hidden\n");
    std::os::unix::fs::symlink(
        hub.knowledge.join("AGENTS.md"),
        hub.knowledge.join("skills/pdf/agents-link.md"),
    )
    .unwrap();
    let page = get(&hub, "/skills/private/pdf").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(
        page.body
            .contains("/skills/private/pdf/files/scripts/run.sh"),
        "{}",
        page.body
    );
    assert!(page.body.contains("It has scripts"));
    assert!(page.body.contains("data-copy="));
    let script = get(&hub, "/skills/private/pdf/files/scripts/run.sh").await;
    assert_eq!(script.status, StatusCode::OK);
    assert!(
        script.body.contains("echo &#60;b&#62;hi&#60;/b&#62;"),
        "{}",
        script.body
    );
    assert!(!script.body.contains("<b>hi"));
    assert!(script.body.contains("A script."));
    let md = get(&hub, "/skills/private/pdf/files/references/notes.md").await;
    assert_eq!(md.status, StatusCode::OK);
    assert!(md.body.contains("<h1>Notes</h1>"));
    assert!(!md.body.contains("<script>alert"));
    for path in [
        "/skills/private/pdf/files/.secret",
        "/skills/private/pdf/files/agents-link.md",
        "/skills/private/pdf/files/%2E%2E/%2E%2E/AGENTS.md",
        "/skills/private/pdf/files/..%2F..%2FAGENTS.md",
        "/skills/private/pdf/files/references/missing.md",
        "/skills/private/nope/files/SKILL.md",
    ] {
        let got = get(&hub, path).await;
        assert_eq!(got.status, StatusCode::NOT_FOUND, "{path}: {}", got.body);
    }
}

#[tokio::test]
async fn the_list_groups_marks_conflicts_and_filters_what_needs_attention() {
    let hub = hub();
    // Claude Code's own copy of keep, with different text.
    write(
        &hub.home.join(".claude/skills/keep/SKILL.md"),
        "---\ndescription: An older copy\n---\nOld\n",
    );
    let list = get(&hub, "/skills").await;
    assert_eq!(list.status, StatusCode::OK);
    assert!(list.body.contains("From acme/tools"), "{}", list.body);
    assert!(
        list.body.contains(r#"aria-label="Conflict""#),
        "{}",
        list.body
    );
    let scoped = get(&hub, "/skills?scope=shop").await;
    assert!(scoped.body.contains("From acme/shop-tools"));
    // A drawer is drawn with its page when its row is open (closed rows fetch it).
    let attention = get(&hub, "/skills?attention=1&open=private/keep").await;
    assert!(
        attention
            .body
            .contains("Conflict with ~/.claude/skills/keep"),
        "{}",
        attention.body
    );
    assert!(!attention.body.contains(">tidy<"));
    let select = get(&hub, "/skills?select=1").await;
    assert!(
        select
            .body
            .contains("form=\"bulk\" name=\"s\" value=\"private/keep\"")
    );
    assert!(select.body.contains("id=\"bulk\""));
    let searched = get(&hub, "/skills?q=keep&attention=1").await;
    assert!(searched.body.contains("keep"));
    assert!(!searched.body.contains("value=\"private/pdf\""));
}

#[tokio::test]
async fn a_global_skill_its_only_project_shadows_shows_on_home_and_skills_not_machines() {
    let hub = hub();
    write(
        &hub.shop.join(".agents/skills/c/SKILL.md"),
        "---\ndescription: The shop's own C\n---\n",
    );
    write(
        &hub.knowledge.join("mixtape/placements.toml"),
        "[global.c]\nonly-projects = [\"shop\"]\n",
    );
    let said = "shop has its own c skill, so this global one is used nowhere";
    let home = get(&hub, "/").await;
    assert!(home.body.contains(said), "{}", home.body);
    let attention = get(&hub, "/skills?attention=1&open=private/c").await;
    assert!(attention.body.contains(said), "{}", attention.body);
    let machines = get(&hub, "/machines").await;
    assert_eq!(machines.status, StatusCode::OK);
    assert!(!machines.body.contains("has its own"), "{}", machines.body);
}

/// Links Knowledge's `name` into Claude Code's skills folder, as mxtp would, and makes
/// Codex's folder, so both agents are set up on the hub's machine.
fn claude_has(hub: &Hub, name: &str) {
    fs::create_dir_all(hub.home.join(".codex/skills")).unwrap();
    fs::create_dir_all(hub.home.join(".claude/skills")).unwrap();
    std::os::unix::fs::symlink(
        hub.knowledge.join("skills").join(name),
        hub.home.join(".claude/skills").join(name),
    )
    .unwrap();
}

#[tokio::test]
async fn nothing_is_flagged_missing_before_an_update_reaches_this_machine() {
    let hub = hub();
    claude_has(&hub, "pdf");
    let list = get(&hub, "/skills").await;
    assert_eq!(list.status, StatusCode::OK);
    // Codex lacks a, b, c and keep only because nothing has been sent yet.
    assert!(!list.body.contains("No agent has it"), "{}", list.body);
    assert!(!list.body.contains("Not in "), "{}", list.body);
    let attention = get(&hub, "/skills?attention=1").await;
    assert!(
        !attention.body.contains("value=\"private/a\""),
        "{}",
        attention.body
    );
    let home = get(&hub, "/").await;
    // Even without a remote, Knowledge is ready to sync once a passkey exists (machines fetch
    // pinned trees from the hub, so no remote warning appears): the passkey leads, and its
    // one check turns background sync on.
    assert!(
        home.body.contains("Add your passkey")
            && home
                .body
                .contains("Check it once and everything syncs on its own"),
        "{}",
        home.body
    );
    assert!(!home.body.contains("remote"), "{}", home.body);
    assert!(!home.body.contains("Claude can"), "{}", home.body);
}

#[tokio::test]
async fn once_applied_only_what_the_owner_asked_for_and_is_missing_is_flagged() {
    let hub = hub_with(true);
    claude_has(&hub, "pdf");
    let list = get(&hub, "/skills").await;
    assert_eq!(list.status, StatusCode::OK);
    // a is wanted by every agent and none has it.
    assert!(list.body.contains("No agent has it"), "{}", list.body);
    // pdf is off for Codex, so Codex lacking it is what the owner asked for.
    assert!(!list.body.contains("Not in Codex"), "{}", list.body);
    let attention = get(&hub, "/skills?attention=1&open=private/pdf").await;
    assert!(attention.body.contains("private/a"), "{}", attention.body);
    // pdf needs a look only for the script in its notes (the content scanner), never
    // for Codex lacking it.
    assert!(
        !attention.body.contains("Not in Codex"),
        "{}",
        attention.body
    );
    assert!(
        attention.body.contains(
            r#"<span class="risk-place">references/notes.md, line 2</span><span class="risk-label">Script or HTML</span>"#
        ),
        "{}",
        attention.body
    );
    let home = get(&hub, "/").await;
    assert!(
        !home.body.contains("Nothing has been sent"),
        "{}",
        home.body
    );
}

#[tokio::test]
async fn bulk_and_new_skill_refusals_answer_the_page_script_in_json() {
    // A non-JSON answer makes passkey.js post the form again as a plain one.
    let hub = hub();
    let before = commits(&hub.knowledge);
    let is_json = |g: &Got| g.body.starts_with(r#"{"error":""#);
    let none = post_with(&hub, "/skills/bulk", &[("action", "on")], &hub.csrf, true).await;
    assert_eq!(none.status, StatusCode::BAD_REQUEST);
    assert!(is_json(&none), "{}", none.body);
    assert!(none.body.contains("Pick at least one skill first."));
    let stale = "0".repeat(64);
    let forbidden = post_with(
        &hub,
        "/skills/bulk",
        &[("action", "on"), ("s", "private/a")],
        &stale,
        true,
    )
    .await;
    assert_eq!(forbidden.status, StatusCode::FORBIDDEN);
    assert!(is_json(&forbidden), "{}", forbidden.body);
    let new = post_with(
        &hub,
        "/skills/new",
        &[
            ("name", "fresh"),
            ("description", "New"),
            ("where", "global"),
        ],
        &stale,
        true,
    )
    .await;
    assert_eq!(new.status, StatusCode::FORBIDDEN);
    assert!(is_json(&new), "{}", new.body);
    // A plain form post still gets text.
    let plain = post(&hub, "/skills/bulk", &[("action", "on")]).await;
    assert_eq!(plain.status, StatusCode::BAD_REQUEST);
    assert!(!plain.body.starts_with('{'));
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn markdown_preview_requires_auth_strips_frontmatter_and_sanitises() {
    let hub = hub();
    // Markdown editors offer the Edit/Preview tabs; non-markdown skill scripts do not.
    let md_edit = get(&hub, "/skills/private/pdf/edit").await;
    assert_eq!(md_edit.status, StatusCode::OK);
    assert!(
        md_edit
            .body
            .contains(r#"data-md-editor="/preview/markdown""#),
        "{}",
        md_edit.body
    );
    let sh_edit = get(&hub, "/skills/private/pdf/edit/scripts/run.sh").await;
    assert_eq!(sh_edit.status, StatusCode::OK);
    assert!(
        !sh_edit.body.contains("data-md-editor="),
        "non-markdown script should not show preview tab"
    );

    // Valid authenticated preview renders sanitized markdown without YAML frontmatter.
    let preview = post(
        &hub,
        "/preview/markdown",
        &[(
            "text",
            "---\nname: pdf\ndescription: Reads PDFs\n---\n# Preview Heading\n\n<script>alert(1)</script>\n\n**bold**\n",
        )],
    )
    .await;
    assert_eq!(preview.status, StatusCode::OK);
    assert!(
        preview.body.contains("<h1>Preview Heading</h1>"),
        "{}",
        preview.body
    );
    assert!(
        preview.body.contains("<strong>bold</strong>"),
        "{}",
        preview.body
    );
    assert!(!preview.body.contains("<script"), "{}", preview.body);
    assert!(
        !preview.body.contains("description: Reads PDFs"),
        "{}",
        preview.body
    );

    // Blank markdown answers with the empty preview notice.
    let blank = post(&hub, "/preview/markdown", &[("text", "   \n")]).await;
    assert_eq!(blank.status, StatusCode::OK);
    assert!(blank.body.contains("Nothing to preview yet."));

    // Bad CSRF is refused with 403.
    let stale = "0".repeat(64);
    let refused = post_with(
        &hub,
        "/preview/markdown",
        &[("text", "# Hi")],
        &stale,
        false,
    )
    .await;
    assert_eq!(refused.status, StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn ux_slice_3_settings_noscript_and_muted_machine_context() {
    let hub = hub();
    let skills = get(&hub, "/skills").await;
    assert_eq!(skills.status, StatusCode::OK);
    assert!(
        skills
            .body
            .contains(r#"class="scope-machine">test-hub</span>"#),
        "{}",
        skills.body
    );
    assert!(
        !skills.body.contains(r#"id="machine-pick""#),
        "no disabled-only machine dropdown"
    );

    let settings = get(&hub, "/settings").await;
    assert_eq!(settings.status, StatusCode::OK);
    assert!(
        settings.body.contains(
            r#"<noscript><button class="button-plain" type="submit">Save</button></noscript>"#
        ),
        "Push project repos Save button is noscript-only"
    );
    assert!(
        settings.body.contains(r#"class="toggle"><input type="checkbox" name="push_after_save" value="1" role="switch""#)
            && settings.body.contains(r#"<span class="toggle-label">Push project repos</span>"#),
        "Push project repos uses the same .toggle switch frame as sibling settings"
    );

    let subagents_off = get(&hub, "/subagents").await;
    assert_eq!(subagents_off.status, StatusCode::OK);
    assert!(
        subagents_off.body.contains("Subagents are off"),
        "Subagents is off by default"
    );
    let toggle_on = post(&hub, "/settings/subagents", &[("mode", "on")]).await;
    assert_eq!(toggle_on.status, StatusCode::SEE_OTHER);
    let subagents = get(&hub, "/subagents").await;
    assert_eq!(subagents.status, StatusCode::OK);
    assert!(
        subagents.body.contains("~/.claude/agents") && subagents.body.contains("~/.codex/agents"),
        "Subagents subtitle mentions both Claude Code and Codex paths"
    );

    write(&hub.home.join("state/dist/mxtp-linux-x86_64"), "build");
    let machines = get(&hub, "/machines").await;
    assert_eq!(machines.status, StatusCode::OK);
    assert!(
        machines.body.contains(
            "<section class=\"section\">\n    <form method=\"post\" action=\"/machines/pair\""
        ),
        "Add a machine form sits inside a .section sheet: {}",
        machines.body
    );

    let activity_empty = get(&hub, "/mcp/activity").await;
    assert_eq!(activity_empty.status, StatusCode::OK);
    assert!(
        activity_empty
            .body
            .contains("No gateway calls recorded yet."),
        "unfiltered empty activity page uses 'No gateway calls recorded yet.'"
    );
    let activity_filtered = get(&hub, "/mcp/activity?q=missing").await;
    assert_eq!(activity_filtered.status, StatusCode::OK);
    assert!(
        activity_filtered
            .body
            .contains("No matching gateway calls."),
        "filtered empty activity page uses 'No matching gateway calls.'"
    );
}

#[tokio::test]
async fn mcp_activity_uses_dedicated_table_semantic_badges_and_pagination() {
    use mixtape_gateway::log::{Entry, UseLog, Verdict};
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(&knowledge, &[("AGENTS.md", "# Rules\n")]);
    let state_dir = home.join("state");
    fs::create_dir_all(&state_dir).unwrap();
    let log = UseLog::open(&state_dir);
    for i in 0..35u64 {
        let (verdict, allowed, reason, call_ref) = match i {
            0 => (
                Verdict::Error,
                false,
                "upstream timed out".to_owned(),
                "call_err00000000001".to_owned(),
            ),
            1 => (
                Verdict::Denied,
                false,
                "tool not allowed".to_owned(),
                "call_den00000000002".to_owned(),
            ),
            2 => (
                Verdict::ApprovalPending,
                false,
                "awaiting owner".to_owned(),
                "call_app00000000003".to_owned(),
            ),
            _ => (Verdict::Allowed, true, String::new(), String::new()),
        };
        log.record(Entry {
            at: 1_765_000_000 + i * 60,
            machine: "laptop".to_owned(),
            server: "github".to_owned(),
            tool: format!("tool_{i:02}"),
            allowed,
            reason,
            times: 1,
            call_ref,
            verdict: Some(verdict),
            duration_ms: Some(42 + i),
            http_status: None,
        });
    }
    log.flush();
    drop(log);

    let sources = Sources {
        home: home.clone(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &state_dir, std::time::Duration::from_secs(60)).unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let hub = Hub {
        _tmp: tmp,
        home,
        knowledge: PathBuf::new(),
        shop: PathBuf::new(),
        global_lock: PathBuf::new(),
        app: serve::hub(state, LOGIN),
        cookie,
        csrf,
    };

    let page = get(&hub, "/mcp/activity").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(
        page.body.contains(r#"<table class="activity-table">"#),
        "uses dedicated .activity-table, not .mcp-grid"
    );
    assert!(!page.body.contains(r#"class="mcp-grid""#));
    assert!(page.body.contains(r#"<tbody data-capped="25">"#));
    assert!(
        page.body.contains("Show more (10 remaining)"),
        "paginates past 25 rows: {}",
        page.body
    );
    assert!(page.body.contains("badge badge-ok"));
    assert!(page.body.contains("badge badge-problem"));
    assert!(page.body.contains("badge badge-warn"));
    assert_eq!(page.body.matches("<tr hidden>").count(), 10);

    // Filtering searches across all rows (including the oldest entry beyond row 25) unpaginated.
    let filtered = get(&hub, "/mcp/activity?q=tool_00").await;
    assert_eq!(filtered.status, StatusCode::OK);
    assert!(filtered.body.contains("tool_00"));
    assert!(filtered.body.contains("badge badge-problem"));
    assert!(!filtered.body.contains("<tr hidden>"));
    assert!(!filtered.body.contains("Show more"));
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // seeds 25 notes, 20 outside notes, and a pending machine proposal
async fn memory_paginates_in_mixtape_and_surfaces_pending_proposals_above() {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    let mut files: Vec<(String, String)> = vec![("AGENTS.md".into(), "# Rules\n".into())];
    for i in 0..25 {
        files.push((
            format!("memory/note-{i:02}.md"),
            format!(
                "---\nname: note-{i:02}\ndescription: Note number {i}\nmetadata:\n  type: reference\n  host: all\n---\nBody {i}.\n"
            ),
        ));
    }
    let refs: Vec<(&str, &str)> = files
        .iter()
        .map(|(k, v)| (k.as_str(), v.as_str()))
        .collect();
    repo(&knowledge, &refs);
    let shop = home.join("Projects/shop");
    repo(&shop, &[("AGENTS.md", "# Shop\n")]);
    // 20 outside notes in Claude Code's per-repo memory dir for `shop`.
    let encoded: String = shop
        .canonicalize()
        .unwrap()
        .to_string_lossy()
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
        .collect();
    let claude_mem = home.join(".claude/projects").join(encoded).join("memory");
    for i in 0..20 {
        write(&claude_mem.join(format!("outside-{i:02}.md")), "Outside\n");
    }

    let state_dir = home.join("state");
    let writer = Writer::open(ORIGIN, &state_dir, std::time::Duration::from_secs(60)).unwrap();
    let machine_token = writer.clients.pair("laptop", "me", None).unwrap().token;
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
    };
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let hub = Hub {
        _tmp: tmp,
        home,
        knowledge,
        shop,
        global_lock: PathBuf::new(),
        app: serve::hub(state, LOGIN),
        cookie,
        csrf,
    };

    // Submit a pending machine memory proposal via /api/proposals.
    let prop_body = serde_json::json!({
        "key": format!("{:032x}", 1),
        "kind": "note",
        "name": "incoming-note",
        "files": [{"path": "incoming-note.md", "content": "RnJvbSBsYXB0b3AuCg=="}],
        "found": "~/.claude/projects/-home-u-Projects-shop/memory/incoming-note.md",
        "project": "shop",
    })
    .to_string();
    let submit = send(
        &hub,
        Request::post("/api/proposals")
            .header("tailscale-user-login", LOGIN)
            .header(header::AUTHORIZATION, format!("Bearer {machine_token}"))
            .header(header::CONTENT_TYPE, "application/json")
            .body(Body::from(prop_body))
            .unwrap(),
    )
    .await;
    assert_eq!(submit.status, StatusCode::CREATED, "{}", submit.body);

    let page = get(&hub, "/memory").await;
    assert_eq!(page.status, StatusCode::OK);
    let from_pos = page
        .body
        .find(r#"id="from-machines""#)
        .expect("pending proposals section rendered");
    let in_mixtape_pos = page
        .body
        .find(r#"id="in-mixtape""#)
        .expect("in-mixtape section rendered");
    assert!(
        from_pos < in_mixtape_pos,
        "From your machines renders above In Mixtape when proposals wait"
    );
    assert!(
        page.body.contains("Show more (10 remaining)"),
        "In Mixtape paginates 25 notes to 15 + Show more (10 remaining)"
    );
    assert!(
        page.body.contains("Show more (5 remaining)"),
        "Outside Mixtape paginates 20 notes to 15 + Show more (5 remaining)"
    );

    // Filtering searches across all 25 notes and reveals note-24 unpaginated.
    let filtered = get(&hub, "/memory?q=note-24").await;
    assert_eq!(filtered.status, StatusCode::OK);
    assert!(filtered.body.contains("note-24"));
    let in_section = &filtered.body[filtered.body.find(r#"id="in-mixtape""#).unwrap()
        ..filtered.body.find(r#"id="outside""#).unwrap()];
    assert!(!in_section.contains(" hidden>"));
    assert!(!in_section.contains("Show more"));
}

#[tokio::test]
async fn wave_c_all_scope_grammar_to_review_groups_and_controls() {
    let hub = hub();
    // Create a Claude marker so More settings renders on /instructions.
    fs::create_dir_all(hub.home.join(".claude")).unwrap();
    // Seed an active outside hook + flagged file (pdf already has <script> in references/notes.md).
    write(
        &hub.home.join(".claude/settings.json"),
        r#"{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"echo wave-c"}]}]}}"#,
    );
    // Home: 2+ categories in To review (Flags & problems for flagged pdf + Incoming & updates for outside hook)
    // -> shows category sub-headers and unified action verbs (never "Show").
    let home = get(&hub, "/").await;
    assert_eq!(home.status, StatusCode::OK);
    assert!(
        home.body.contains(r#"href="/skills?scope=all""#),
        "Home Skills tile links to ?scope=all when projects exist"
    );
    assert!(
        home.body.contains(r#"href="/instructions?scope=all""#),
        "Home Instructions tile links to ?scope=all when projects exist"
    );
    assert!(
        home.body.contains("Flags &amp; problems"),
        "Home To review shows Flags & problems sub-header: {}",
        home.body
    );
    assert!(
        home.body.contains("Incoming &amp; updates"),
        "Home To review shows Incoming & updates sub-header: {}",
        home.body
    );
    assert!(
        !home.body.contains(r#"<span class="link-cap">Show</span>"#),
        "Home To review must not use vague Show action label"
    );
    assert!(
        home.body
            .contains(r#"<span class="link-cap">Review</span>"#),
        "Flagged item uses Review action label"
    );

    // /instructions (Global) shows singular "1 file" and hides Save button inside <noscript>.
    let instr_global = get(&hub, "/instructions").await;
    assert_eq!(instr_global.status, StatusCode::OK);
    assert!(
        instr_global.body.contains(">1 file<"),
        "expected singular '1 file', got: {}",
        instr_global.body
    );
    assert!(
        !instr_global.body.contains(">1 files<"),
        "must not render '1 files'"
    );
    assert!(
        instr_global.body.contains(r#"data-optimistic="autosave""#)
            && instr_global.body.contains(
                r#"<noscript><button class="button-plain" type="submit">Save</button></noscript>"#
            ),
        "More settings select autosaves and hides Save inside <noscript>"
    );

    // /instructions?scope=all shows both Global and shop AGENTS.md with scope badges.
    let instr_all = get(&hub, "/instructions?scope=all").await;
    assert_eq!(instr_all.status, StatusCode::OK);
    assert!(instr_all.body.contains(">2 files<"));
    assert!(
        instr_all
            .body
            .contains(r#"<span class="badge scope-badge">Global</span>"#)
    );
    assert!(
        instr_all
            .body
            .contains(r#"<span class="badge scope-badge">shop</span>"#)
    );

    // /skills?scope=all shows all 6 skills (5 global + 1 shop) with scope badges.
    let skills_all = get(&hub, "/skills?scope=all").await;
    assert_eq!(skills_all.status, StatusCode::OK);
    assert!(skills_all.body.contains(">6 skills<"));
    assert!(
        skills_all
            .body
            .contains(r#"<span class="badge scope-badge">Global</span>"#)
    );
    assert!(
        skills_all
            .body
            .contains(r#"<span class="badge scope-badge">shop</span>"#)
    );

    // Settings CLI token row uses inline details.confirm-remove with Cancel & Confirm revoke.
    let state_dir = hub.home.join("state");
    let tokens_store = mixtape_web::tokens::CliTokens::open(&state_dir);
    let _ = tokens_store.create("dev-laptop").unwrap();
    let settings = get(&hub, "/settings").await;
    assert_eq!(settings.status, StatusCode::OK);
    assert!(settings.body.contains("dev-laptop"));
    assert!(settings.body.contains(r#"data-key="revoke-token/"#));
    assert!(settings.body.contains("Confirm revoke"));
    assert!(settings.body.contains("data-close-details>Cancel</button>"));
}

#[tokio::test]
async fn home_agent_cleanup_tip_renders_only_when_signed_in_with_review_items() {
    // 1. Signed in with review items (pdf/references/notes.md is flagged by the scanner).
    let hub = hub();
    let signed_in = get(&hub, "/").await;
    assert_eq!(signed_in.status, StatusCode::OK);
    assert!(signed_in.body.contains("To review"), "{}", signed_in.body);
    assert!(
        signed_in
            .body
            .contains(r#"class="agent-tip" data-home-tip hidden"#),
        "signed-in Home with review items should render the agent cleanup callout: {}",
        signed_in.body
    );
    assert!(
        signed_in
            .body
            .contains("Let your coding agent clean this up")
            && signed_in.body.contains(
                "Use $mixtape to import my outside skills, notes, hooks, and MCPs and clean up anything flagged on my hub."
            )
            && signed_in.body.contains("data-home-tip-copy")
            && signed_in.body.contains("data-home-tip-dismiss"),
        "callout must contain plain-English copy, prompt snippet, copy and dismiss controls"
    );
    assert!(
        signed_in.body.contains("/home-tip.js"),
        "signed-in Home with review items must load home-tip.js"
    );

    // 2. Signed out with review items: never renders the callout or loads home-tip.js.
    let signed_out_req = Request::get("/")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let signed_out = send(&hub, signed_out_req).await;
    assert_eq!(signed_out.status, StatusCode::OK);
    assert!(signed_out.body.contains("To review"));
    assert!(
        !signed_out.body.contains("data-home-tip") && !signed_out.body.contains("home-tip.js"),
        "signed-out Home must omit the agent cleanup callout and script"
    );

    // 3. Clean signed-in hub (0 review items): renders nothing at all.
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            (
                "skills/clean/SKILL.md",
                "---\nname: clean\ndescription: Clean skill\n---\n# Clean\n",
            ),
        ],
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(
        ORIGIN,
        &home.join("state"),
        std::time::Duration::from_mins(30),
    )
    .unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let app = serve::hub(
        AppState::new(sources, "clean-hub", Vec::new(), Some(writer)),
        LOGIN,
    );
    let res = app
        .oneshot(
            Request::get("/")
                .header("tailscale-user-login", LOGIN)
                .header(header::COOKIE, format!("{COOKIE}={cookie}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(res.status(), StatusCode::OK);
    let clean_body =
        String::from_utf8_lossy(&to_bytes(res.into_body(), 1 << 22).await.unwrap()).into_owned();
    assert!(
        !clean_body.contains("To review"),
        "expected clean Home with 0 review items: {clean_body}"
    );
    assert!(
        !clean_body.contains("data-home-tip") && !clean_body.contains("home-tip.js"),
        "clean Home must omit the agent cleanup callout and script: {clean_body}"
    );
}

#[tokio::test]
async fn project_group_and_drawer_offer_move_to_global_and_global_never_does() {
    let hub = hub();

    let proj_page = get(&hub, "/skills?scope=shop").await;
    assert_eq!(proj_page.status, StatusCode::OK);
    assert!(
        proj_page
            .body
            .contains(r#"aria-label="Move every skill from acme/shop-tools to Global""#)
    );
    assert!(
        !proj_page
            .body
            .contains(r#"aria-label="Move every skill from acme/tools to Global""#)
    );

    let all_page = get(&hub, "/skills?scope=all").await;
    assert_eq!(all_page.status, StatusCode::OK);
    assert!(
        all_page
            .body
            .contains(r#"aria-label="Move every skill from acme/shop-tools to Global""#)
    );
    assert!(
        !all_page
            .body
            .contains(r#"aria-label="Move every skill from acme/tools to Global""#)
    );

    let global_page = get(&hub, "/skills?scope=global").await;
    assert_eq!(global_page.status, StatusCode::OK);
    assert!(!global_page.body.contains("Move to Global"));

    let signed_out = send(
        &hub,
        Request::get("/skills?scope=shop")
            .header("tailscale-user-login", LOGIN)
            .body(Body::empty())
            .unwrap(),
    )
    .await;
    assert_eq!(signed_out.status, StatusCode::OK);
    assert!(!signed_out.body.contains("Move to Global"));

    let proj_drawer = get(&hub, "/skills/shop/stock/drawer?scope=shop").await;
    assert_eq!(proj_drawer.status, StatusCode::OK);
    assert!(proj_drawer.body.contains(r#"class="place-actions""#));
    assert!(proj_drawer.body.contains("Move to Global"));
    assert!(proj_drawer.body.contains(r#"name="s" value="shop/stock""#));
    assert!(
        proj_drawer
            .body
            .contains(r#"name="back" value="/skills?scope=shop""#)
    );

    let global_drawer = get(&hub, "/skills/private/pdf/drawer?scope=global").await;
    assert_eq!(global_drawer.status, StatusCode::OK);
    assert!(!global_drawer.body.contains("Move to Global"));
}

#[tokio::test]
async fn detail_page_move_to_global_returns_to_global_and_never_404s() {
    let hub = hub();
    let detail = get(&hub, "/skills/shop/stock").await;
    assert_eq!(detail.status, StatusCode::OK);
    assert!(detail.body.contains("Move to Global"));
    assert!(detail.body.contains(r#"name="s" value="shop/stock""#));
    assert!(
        detail
            .body
            .contains(r#"name="back" value="/skills?scope=global""#)
    );

    let ask = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("to", "private"),
            ("s", "shop/stock"),
            ("back", "/skills?scope=global"),
        ],
    )
    .await;
    assert_eq!(ask.status, StatusCode::SEE_OTHER);
    assert!(ask.location.starts_with("/skills/confirm?"));
    let confirm = get(&hub, &ask.location).await;
    assert_eq!(confirm.status, StatusCode::OK);
    assert!(confirm.body.contains("Move 1 skill to Global?"));

    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("to", "private"),
            ("s", "shop/stock"),
            ("back", "/skills?scope=global"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert!(
        done.location.starts_with("/skills?scope=global"),
        "{}",
        done.location
    );
    let landed = get(&hub, &done.location).await;
    assert_eq!(landed.status, StatusCode::OK);
    assert!(landed.body.contains("stock"));
}

fn hub_with_outside_global_lock() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            (
                "skills/keep/SKILL.md",
                "---\nname: keep\ndescription: Keeps things\n---\nBody\n",
            ),
        ],
    );
    let shop = home.join("Projects/shop");
    let shop_lock = r#"{
  "version": 1,
  "skills": {
    "orders": {
      "source": "acme/shop-tools",
      "sourceType": "github",
      "skillPath": "skills/orders/SKILL.md",
      "computedHash": "1111111111111111111111111111111111111111111111111111111111111111"
    },
    "stock": {
      "source": "acme/shop-tools",
      "sourceType": "github",
      "skillPath": "skills/stock/SKILL.md",
      "computedHash": "0000000000000000000000000000000000000000000000000000000000000000"
    }
  }
}
"#;
    repo(
        &shop,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".agents/skills/stock/SKILL.md",
                "---\nname: stock\ndescription: Count stock\n---\nBody\n",
            ),
            (
                ".agents/skills/orders/SKILL.md",
                "---\nname: orders\ndescription: Track orders\n---\nBody\n",
            ),
            ("skills-lock.json", shop_lock),
        ],
    );
    let outside_lock = home.join(".agents/.skill-lock.json");
    write(
        &outside_lock,
        "{\n  \"version\": 3,\n  \"skills\": {\n    \"keep\": {\n      \"source\": \"acme/existing\",\n      \"sourceType\": \"github\",\n      \"sourceUrl\": \"https://github.com/acme/existing.git\",\n      \"skillFolderHash\": \"\"\n    }\n  },\n  \"dismissed\": {}\n}",
    );
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
    };
    let writer = Writer::open(
        ORIGIN,
        &home.join("state"),
        std::time::Duration::from_mins(30),
    )
    .unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let app = serve::hub(
        AppState::new(sources, "test-hub", Vec::new(), Some(writer))
            .with_github_stand_in("http://127.0.0.1:9", outside_lock.clone()),
        LOGIN,
    );
    Hub {
        _tmp: tmp,
        home,
        knowledge,
        shop,
        global_lock: outside_lock,
        app,
        cookie,
        csrf,
    }
}

#[tokio::test]
async fn moving_project_group_to_global_carries_outside_global_lock_atomically() {
    let hub = hub_with_outside_global_lock();
    let outside_lock = hub.global_lock.clone();

    let confirm = get(
        &hub,
        "/skills/confirm?action=move&s=shop%2Fstock&s=shop%2Forders&to=private&back=%2Fskills%3Fscope%3Dshop",
    )
    .await;
    assert_eq!(confirm.status, StatusCode::OK);
    assert!(confirm.body.contains("Move 2 skills to Global?"));
    assert!(
        confirm
            .body
            .contains("The skills CLI&#39;s record of stock (from acme/shop-tools):")
            && confirm
                .body
                .contains("The skills CLI&#39;s record of orders (from acme/shop-tools):"),
        "{}",
        confirm.body
    );
    assert!(!confirm.body.contains("Mixtape changes neither lock"));

    // Failed git commit leaves outside global lock untouched.
    fs::write(hub.shop.join(".agents/skills/stock/SKILL.md"), "dirty\n").unwrap();
    let before_lock = fs::read_to_string(&outside_lock).unwrap();
    let failed = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("to", "private"),
            ("s", "shop/stock"),
            ("s", "shop/orders"),
            ("back", "/skills?scope=shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(failed.status, StatusCode::CONFLICT);
    assert_eq!(fs::read_to_string(&outside_lock).unwrap(), before_lock);
    git(
        &hub.shop,
        &["checkout", "--", ".agents/skills/stock/SKILL.md"],
    );

    let (k0, s0) = (commits(&hub.knowledge), commits(&hub.shop));
    let done = post(
        &hub,
        "/skills/bulk",
        &[
            ("action", "move"),
            ("to", "private"),
            ("s", "shop/stock"),
            ("s", "shop/orders"),
            ("back", "/skills?scope=shop"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert_eq!(commits(&hub.knowledge), k0 + 1);
    assert_eq!(commits(&hub.shop), s0 + 1);
    assert!(hub.knowledge.join("skills/stock/SKILL.md").exists());
    assert!(hub.knowledge.join("skills/orders/SKILL.md").exists());
    assert!(!hub.shop.join(".agents/skills/stock").exists());
    assert!(!hub.shop.join(".agents/skills/orders").exists());
    assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");
    assert_eq!(git(&hub.shop, &["status", "--porcelain"]), "");

    let project_lock = fs::read_to_string(hub.shop.join("skills-lock.json")).unwrap();
    assert!(!project_lock.contains("\"stock\""), "{project_lock}");
    assert!(!project_lock.contains("\"orders\""), "{project_lock}");

    let global_lock_after = fs::read_to_string(&outside_lock).unwrap();
    assert!(
        global_lock_after.contains("\"keep\""),
        "{global_lock_after}"
    );
    assert!(
        global_lock_after.contains("\"stock\"")
            && global_lock_after.contains("\"orders\"")
            && global_lock_after.contains("https://github.com/acme/shop-tools.git"),
        "{global_lock_after}"
    );

    let global_view = get(&hub, "/skills?scope=global").await;
    assert_eq!(global_view.status, StatusCode::OK);
    assert!(
        global_view.body.contains("From acme/shop-tools"),
        "moved skills must immediately group under From acme/shop-tools in Global"
    );
    assert!(global_view.body.contains("From acme/existing"));
}
