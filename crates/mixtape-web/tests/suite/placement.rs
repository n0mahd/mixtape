//! The Skills page's per-agent switches and "Use in…", end to end through the router:
//! real git repos in a temp folder, a signed-in session, and the files and commits on disk.

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{Request, StatusCode, header};
use mixtape_core::kernel::Slug;
use mixtape_fs::{Project, Sources};
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

use crate::common::{git, urlencode};
use crate::serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const COOKIE: &str = "__Host-mixtape";
const PLACEMENTS: &str = "mixtape/placements.toml";

fn repo(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "-q", "-b", "main"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.com"]);
    for (rel, text) in files {
        let path = dir.join(rel);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, text).unwrap();
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

struct Hub {
    _tmp: tempfile::TempDir,
    knowledge: PathBuf,
    shop: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

/// A hub whose machine has `agents` set up (by their marker folders), a knowledge repo
/// with `pdf-tools` and `stock`, and two projects: `shop` (with its own `stock` and
/// `labels`) and `cafe`.
async fn hub(agents: &[&str]) -> Hub {
    hub_with(agents, 0).await
}

/// Like [`hub`], with `extra` more global skills.
async fn hub_with(agents: &[&str], extra: usize) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    for marker in agents {
        fs::create_dir_all(home.join(marker)).unwrap();
    }
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            (
                "skills/pdf-tools/SKILL.md",
                "---\ndescription: Read PDFs\n---\nBody\n",
            ),
            (
                "skills/stock/SKILL.md",
                "---\ndescription: The global stock\n---\nBody\n",
            ),
            ("memory/other.md", "---\nname: other\n---\nUntouched.\n"),
        ],
    );
    for i in 0..extra {
        let dir = knowledge.join(format!("skills/skill-{i}"));
        fs::create_dir_all(&dir).unwrap();
        fs::write(
            dir.join("SKILL.md"),
            "---\ndescription: One of many\n---\nBody\n",
        )
        .unwrap();
    }
    let shop = home.join("Projects/shop");
    repo(
        &shop,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".agents/skills/stock/SKILL.md",
                "---\ndescription: Count\n---\nBody\n",
            ),
            (
                ".agents/skills/labels/SKILL.md",
                "---\ndescription: Print labels\n---\nBody\n",
            ),
        ],
    );
    let cafe = home.join("Projects/cafe");
    repo(&cafe, &[("AGENTS.md", "# Cafe\n")]);
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![
            Project {
                name: Slug::new("cafe").unwrap(),
                root: cafe,
            },
            Project {
                name: Slug::new("shop").unwrap(),
                root: shop.clone(),
            },
        ],
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let app = serve::hub(
        AppState::new(sources, "test-hub", Vec::new(), Some(writer)),
        LOGIN,
    );
    let mut hub = Hub {
        _tmp: tmp,
        knowledge,
        shop,
        app,
        cookie,
        csrf: String::new(),
    };
    let (_, _, page) = send(&hub, get(&hub, "/skills", true)).await;
    let marker = r#"name="mixtape-csrf" content=""#;
    let at = page.find(marker).unwrap() + marker.len();
    // Masked afresh for each answer, so read to the closing quote.
    let end = at + page[at..].find('"').unwrap();
    page[at..end].clone_into(&mut hub.csrf);
    hub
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
        req = req.header(header::COOKIE, format!("{COOKIE}={}", hub.cookie));
    }
    req.body(Body::empty()).unwrap()
}

fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> Request<Body> {
    let body: String = fields
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .body(Body::from(body))
        .unwrap()
}

fn json(mut req: Request<Body>) -> Request<Body> {
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    req
}

/// The page script's view of an answer: its status, whether it is JSON, and the body.
async fn send_json(hub: &Hub, req: Request<Body>) -> (StatusCode, bool, String) {
    let res = hub.app.clone().oneshot(json(req)).await.unwrap();
    let status = res.status();
    let is_json = res
        .headers()
        .get(header::CONTENT_TYPE)
        .is_some_and(|v| v.to_str().unwrap().contains("application/json"));
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    (status, is_json, String::from_utf8_lossy(&body).into_owned())
}

fn head(hub: &Hub) -> String {
    git(&hub.knowledge, &["rev-parse", "HEAD"])
}

fn placements(hub: &Hub) -> Option<String> {
    fs::read_to_string(hub.knowledge.join(PLACEMENTS)).ok()
}

/// The `<button>` of the switch whose label starts with `label`.
fn switch<'a>(page: &'a str, label: &str) -> &'a str {
    let at = page
        .find(&format!(r#"aria-label="{label}"#))
        .unwrap_or_else(|| panic!("no switch {label}"));
    let start = page[..at].rfind("<button").unwrap();
    let end = at + page[at..].find('>').unwrap();
    &page[start..=end]
}

#[tokio::test]
async fn a_switch_writes_the_placements_file_and_commits_exactly_it() {
    let hub = hub(&[".claude", ".codex"]).await;
    fs::write(hub.knowledge.join("memory/other.md"), "dirty, not ours\n").unwrap();
    let (_, _, page) = send(&hub, get(&hub, "/skills/private/pdf-tools", true)).await;
    assert!(switch(&page, "Codex uses pdf-tools").contains(r#"aria-checked="true""#));
    assert!(
        page.contains("data-send-on-save"),
        "sending is on by default"
    );

    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "codex"),
                ("on", "0"),
                ("back", "page"),
                ("scope", "global"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location
            .starts_with("/skills/private/pdf-tools?scope=global&turned=off&agent=codex&saved="),
        "{location}"
    );
    let text = placements(&hub).unwrap();
    assert!(
        text.contains("[global.pdf-tools]\noff = [\"codex\"]"),
        "{text}"
    );
    assert_eq!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
        "Turn pdf-tools off for Codex in Mixtape"
    );
    assert_eq!(
        git(
            &hub.knowledge,
            &["show", "--name-only", "--format=", "HEAD"]
        )
        .trim(),
        PLACEMENTS
    );
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("memory/other.md")).unwrap(),
        "dirty, not ours\n",
        "an unrelated edit stays out of the commit"
    );

    let (_, _, page) = send(&hub, get(&hub, &location, true)).await;
    assert!(page.contains("Turned off for Codex"), "flash");
    assert!(switch(&page, "Codex uses pdf-tools").contains(r#"aria-checked="false""#));
    assert!(switch(&page, "Claude uses pdf-tools").contains(r#"aria-checked="true""#));
    assert!(page.contains("On for 1 of 2 agents"));

    // The same switch again changes nothing and commits nothing.
    let before = head(&hub);
    let (_, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "codex"),
                ("on", "0"),
                ("back", "page"),
            ],
        ),
    )
    .await;
    assert!(location.ends_with("&unchanged=1"), "{location}");
    assert_eq!(head(&hub), before);
    let (_, _, page) = send(&hub, get(&hub, &location, true)).await;
    assert!(page.contains("Nothing changed"));

    // Back on: the entry goes, so the file lists only exceptions.
    send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "1")],
        ),
    )
    .await;
    assert!(!placements(&hub).unwrap().contains("pdf-tools"));
}

#[tokio::test]
async fn the_page_script_gets_json_and_plain_forms_get_a_redirect() {
    let hub = hub(&[".claude", ".codex"]).await;
    let mut req = post(
        &hub,
        "/skills/private/pdf-tools/agents",
        &[
            ("csrf", &hub.csrf),
            ("agent", "claude-code"),
            ("on", "0"),
            ("back", "list"),
            ("scope", "shop"),
        ],
    );
    req.headers_mut()
        .insert(header::ACCEPT, "application/json".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK);
    let done: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert!(
        done["next"].as_str().unwrap().starts_with(
            "/skills?scope=shop&open=private/pdf-tools&turned=off&agent=claude-code&saved="
        ),
        "{body}"
    );
    assert_eq!(done["ok"], true, "{body}");
    // A save never asks for the passkey (decision 0108); with sync off here it is saved.
    assert_eq!(done["send"], false, "{body}");
    assert_eq!(done["needs_passkey"], false, "{body}");
    assert_eq!(done["sent"], false, "{body}");
    assert_eq!(done["message"], "Saved", "{body}");
    // Without script: a redirect to the list with the row open and the flash.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "claude-code"),
                ("on", "1"),
                ("back", "list"),
                ("scope", "shop"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let (_, _, list) = send(&hub, get(&hub, &location, true)).await;
    assert!(list.contains("Turned on for Claude"));
    assert!(
        list.contains(r#"<details class="row" open>"#),
        "row reopened"
    );
    assert!(list.contains("autofocus"), "focus returns to the row");
}

#[tokio::test]
async fn a_stale_token_or_another_origin_writes_nothing() {
    let hub = hub(&[".claude", ".codex"]).await;
    let before = head(&hub);
    let fields = [("agent", "codex"), ("on", "0")];
    let mut stale = vec![("csrf", "0".repeat(64))];
    stale.extend(fields.iter().map(|(k, v)| (*k, (*v).to_owned())));
    let stale: Vec<(&str, &str)> = stale.iter().map(|(k, v)| (*k, v.as_str())).collect();
    let (status, ..) = send(&hub, post(&hub, "/skills/private/pdf-tools/agents", &stale)).await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    let mut other = post(
        &hub,
        "/skills/private/pdf-tools/agents",
        &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "0")],
    );
    other
        .headers_mut()
        .insert(header::ORIGIN, "https://evil.test".parse().unwrap());
    assert_eq!(send(&hub, other).await.0, StatusCode::FORBIDDEN);

    let mut signed_out = post(
        &hub,
        "/skills/private/pdf-tools/use",
        &[("csrf", &hub.csrf), ("use", "only"), ("projects", "shop")],
    );
    signed_out.headers_mut().remove(header::COOKIE);
    assert_eq!(send(&hub, signed_out).await.0, StatusCode::FORBIDDEN);

    assert!(placements(&hub).is_none());
    assert_eq!(head(&hub), before);
}

#[tokio::test]
async fn unknown_agents_skills_and_projects_are_refused() {
    let hub = hub(&[".claude", ".codex"]).await;
    let before = head(&hub);
    for agent in ["t3", "herdr", "nobody", "", "Codex"] {
        let (status, ..) = send(
            &hub,
            post(
                &hub,
                "/skills/private/pdf-tools/agents",
                &[("csrf", &hub.csrf), ("agent", agent), ("on", "0")],
            ),
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{agent}");
    }
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "yes")],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "on must be 0 or 1");
    for path in [
        "/skills/private/nope/agents",
        "/skills/nowhere/pdf-tools/agents",
        "/skills/private/..%2Fpdf-tools/agents",
    ] {
        let (status, ..) = send(
            &hub,
            post(
                &hub,
                path,
                &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "0")],
            ),
        )
        .await;
        assert_eq!(status, StatusCode::NOT_FOUND, "{path}");
    }
    for fields in [
        vec![("use", "only"), ("projects", "elsewhere")],
        vec![("use", "only")],
        vec![("use", "project"), ("project", "../shop")],
        vec![("use", "sideways")],
    ] {
        let mut all = vec![("csrf", hub.csrf.as_str())];
        all.extend(fields.iter().copied());
        let (status, ..) = send(&hub, post(&hub, "/skills/private/pdf-tools/use", &all)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{fields:?}");
    }
    assert!(placements(&hub).is_none());
    assert_eq!(head(&hub), before);
}

#[tokio::test]
async fn an_agent_that_cannot_be_kept_away_shows_why() {
    // In a project, the skill sits in .agents/skills, which Codex and Grok Build both
    // read; Grok has no setting to turn a skill off.
    let hub = hub(&[".codex", ".grok"]).await;
    let (_, _, page) = send(&hub, get(&hub, "/skills/shop/stock", true)).await;
    let grok = switch(&page, "Grok uses stock");
    assert!(grok.contains(" disabled"), "{grok}");
    assert!(grok.contains(r#"aria-describedby="why-shop--stock-grok""#));
    assert!(page.contains(
        "Can&#39;t be turned off here: Grok reads the same folder as Codex and has no setting for this."
    ) || page.contains(
        "Can&#x27;t be turned off here: Grok reads the same folder as Codex and has no setting for this."
    ), "reason missing");
    // Codex switches a project's skill off from its home config.toml (keyed by path), so
    // in a repo it can still be turned off.
    assert!(!switch(&page, "Codex uses stock").contains(" disabled"));
    // For a global skill Codex has its own folder and Grok has .grok/skills: both free.
    let (_, _, page) = send(&hub, get(&hub, "/skills/private/pdf-tools", true)).await;
    assert!(!switch(&page, "Codex uses pdf-tools").contains(" disabled"));
    assert!(!switch(&page, "Grok uses pdf-tools").contains(" disabled"));
}

#[tokio::test]
async fn only_these_projects_round_trips() {
    let hub = hub(&[".claude", ".codex"]).await;
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/use",
            &[
                ("csrf", &hub.csrf),
                ("use", "only"),
                ("projects", "shop"),
                ("projects", "cafe"),
                ("back", "list"),
                ("scope", "global"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let text = placements(&hub).unwrap();
    assert!(
        text.contains("[global.pdf-tools]\nonly-projects = [\n    \"cafe\",\n    \"shop\",\n]")
            || text.contains("only-projects = [\"cafe\", \"shop\"]"),
        "{text}"
    );
    assert_eq!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"]).trim(),
        "Use pdf-tools only in cafe and shop in Mixtape"
    );
    let (_, _, list) = send(&hub, get(&hub, &location, true)).await;
    assert!(list.contains("Now used only in the projects you chose"));
    assert!(list.contains(" · used in 2 projects</span>"));
    let (_, _, page) = send(&hub, get(&hub, "/skills/private/pdf-tools", true)).await;
    assert!(page.contains(r#"name="use" value="only" checked"#));
    assert!(page.contains(r#"name="projects" value="shop" checked"#));

    let (_, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/use",
            &[("csrf", &hub.csrf), ("use", "global"), ("back", "page")],
        ),
    )
    .await;
    assert!(location.contains("used=global"), "{location}");
    assert!(!placements(&hub).unwrap().contains("pdf-tools"));
    let (_, _, list) = send(&hub, get(&hub, "/skills", true)).await;
    assert!(!list.contains("place-badge"));
}

#[tokio::test]
async fn a_refused_move_says_why_and_changes_nothing() {
    let hub = hub(&[".claude", ".codex"]).await;
    let before = head(&hub);
    // `shop` already has a skill named stock, so moving the global one there is refused
    // (and moving isn't built yet on this branch; either way nothing may change).
    let (status, _, page) = send(
        &hub,
        post(
            &hub,
            "/skills/private/stock/use",
            &[
                ("csrf", &hub.csrf),
                ("use", "project"),
                ("project", "shop"),
                ("back", "page"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(page.contains(r#"<p class="marginalia warn-note" role="alert">"#));
    assert!(page.contains("Nothing changed") || page.contains("nothing changed"));
    assert!(page.contains(r#"href="/skills/private/stock?scope=global""#));
    assert_eq!(head(&hub), before);
    assert!(hub.knowledge.join("skills/stock/SKILL.md").exists());
}

#[tokio::test]
async fn turning_a_skill_off_for_every_agent_toggles_directly() {
    let hub = hub(&[".claude", ".codex"]).await;
    let fields = [
        ("csrf", hub.csrf.as_str()),
        ("agent", "all"),
        ("on", "0"),
        ("back", "page"),
    ];
    let (status, location, _) = send(
        &hub,
        post(&hub, "/skills/private/pdf-tools/agents", &fields),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let text = placements(&hub).unwrap();
    for id in ["claude-code", "codex", "grok", "pi"] {
        assert!(text.contains(&format!("\"{id}\"")), "{id} not off: {text}");
    }
    let (_, _, page) = send(&hub, get(&hub, &location, true)).await;
    assert!(page.contains("Turned off for every agent"));
    assert!(page.contains("Off for every agent here"));
    assert!(switch(&page, "Every agent uses pdf-tools").contains(r#"aria-checked="false""#));

    // From the list's row switch, toggling stays on the list without forcing the drawer open.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[
                ("csrf", hub.csrf.as_str()),
                ("agent", "all"),
                ("on", "1"),
                ("back", "list"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.starts_with("/skills?scope=global&turned=on&agent=all&saved="),
        "{location}"
    );
}

#[tokio::test]
async fn signed_out_the_switches_show_but_cannot_change() {
    let hub = hub(&[".claude", ".codex"]).await;
    let (_, _, page) = send(&hub, get(&hub, "/skills/private/pdf-tools", false)).await;
    assert!(switch(&page, "Codex uses pdf-tools").contains(" disabled"));
    assert!(page.contains(r#"<a href="/signin?next=/skills/private/pdf-tools">Sign in</a>"#));
}

#[tokio::test]
async fn a_large_store_renders_quickly() {
    let hub = hub_with(
        &[
            ".claude",
            ".codex",
            ".config/opencode",
            ".pi/agent",
            ".gemini/config",
            ".config/amp",
            ".config/muse",
            ".grok",
        ],
        120,
    )
    .await;
    // Setting up read the store once; time the next request, which is the page work.
    let started = std::time::Instant::now();
    let (status, _, page) = send(&hub, get(&hub, "/skills", true)).await;
    let took = started.elapsed();
    assert_eq!(status, StatusCode::OK);
    // Each closed row carries its own switch; its drawer (nine agents' switches) waits
    // until it is opened.
    assert!(page.matches(r#"role="switch""#).count() >= 120);
    assert!(page.matches("data-drawer-src=").count() >= 120);
    let (status, _, drawer) = send(&hub, get(&hub, "/skills/private/skill-7/drawer", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(drawer.matches(r#"role="switch""#).count() >= 8, "{drawer}");
    // Generous for an unoptimised test build; a release build renders this far faster.
    assert!(took < Duration::from_millis(500), "{took:?}");
}

#[tokio::test]
async fn the_page_script_gets_refusals_as_json_so_it_never_posts_again() {
    // passkey.js posts the form again as a plain one when the answer isn't JSON, which
    // would repeat a refused change. Every refusal answers it with {error}.
    let hub = hub(&[".claude", ".codex"]).await;
    let before = head(&hub);
    // A form that can't go ahead: "Only these projects" with nothing ticked.
    let (status, is_json, body) = send_json(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/use",
            &[("csrf", &hub.csrf), ("use", "only")],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert!(is_json, "{body}");
    assert_eq!(
        body,
        r#"{"error":"Pick at least one project. Nothing changed."}"#
    );
    // A change a rule refuses: shop already has a skill named stock.
    let (status, is_json, body) = send_json(
        &hub,
        post(
            &hub,
            "/skills/private/stock/use",
            &[("csrf", &hub.csrf), ("use", "project"), ("project", "shop")],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(is_json && body.starts_with(r#"{"error":""#), "{body}");
    assert!(body.contains("already exists"), "{body}");
    // An unknown agent and a skill that isn't there.
    let (status, is_json, _) = send_json(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[("csrf", &hub.csrf), ("agent", "nobody"), ("on", "0")],
        ),
    )
    .await;
    assert_eq!((status, is_json), (StatusCode::BAD_REQUEST, true));
    let (status, is_json, _) = send_json(
        &hub,
        post(
            &hub,
            "/skills/private/nope/agents",
            &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "0")],
        ),
    )
    .await;
    assert_eq!((status, is_json), (StatusCode::NOT_FOUND, true));
    assert_eq!(head(&hub), before);
    assert!(placements(&hub).is_none());
}

#[tokio::test]
async fn a_signed_out_or_cross_origin_post_is_refused_before_any_work() {
    let hub = hub(&[".claude", ".codex"]).await;
    // Fields that would fail validation, and a skill that doesn't exist: the session
    // check comes first, so each is a plain 403.
    let cases: [(&str, Vec<(&str, &str)>); 4] = [
        (
            "/skills/private/nope/agents",
            vec![("agent", "codex"), ("on", "0")],
        ),
        (
            "/skills/private/pdf-tools/agents",
            vec![("agent", "nobody"), ("on", "yes")],
        ),
        ("/skills/private/pdf-tools/use", vec![("use", "sideways")]),
        ("/skills/private/nope/use", vec![("use", "global")]),
    ];
    for (path, fields) in &cases {
        let mut all = vec![("csrf", hub.csrf.as_str())];
        all.extend(fields.iter().copied());
        let mut signed_out = post(&hub, path, &all);
        signed_out.headers_mut().remove(header::COOKIE);
        assert_eq!(
            send(&hub, signed_out).await.0,
            StatusCode::FORBIDDEN,
            "{path}"
        );
        let mut other = post(&hub, path, &all);
        other
            .headers_mut()
            .insert(header::ORIGIN, "https://evil.test".parse().unwrap());
        let (status, is_json, body) = send_json(&hub, other).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{path}");
        assert!(is_json && body.contains("Sign in again"), "{body}");
    }
}

#[tokio::test]
async fn only_these_projects_for_a_project_skill_is_one_change() {
    let hub = hub(&[".claude", ".codex"]).await;
    let count = |dir: &Path| git(dir, &["rev-list", "--count", "HEAD"]).trim().to_owned();
    let (k_before, shop_before) = (count(&hub.knowledge), count(&hub.shop));
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/shop/labels/use",
            &[
                ("csrf", &hub.csrf),
                ("use", "only"),
                ("projects", "cafe"),
                ("back", "page"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.starts_with("/skills/private/labels?") && location.contains("used=only"),
        "{location}"
    );
    // One commit in the knowledge repo holds the folder and its only-projects entry, so
    // the skill is never global for every project, even for a moment.
    assert_eq!(
        count(&hub.knowledge).parse::<u32>().unwrap(),
        k_before.parse::<u32>().unwrap() + 1
    );
    let files = git(
        &hub.knowledge,
        &["show", "--name-only", "--format=%s", "HEAD"],
    );
    assert!(
        files.starts_with("Move labels to Global and use it only in cafe in Mixtape\n"),
        "{files}"
    );
    assert!(files.contains("skills/labels/SKILL.md"), "{files}");
    assert!(files.contains(PLACEMENTS), "{files}");
    let text = placements(&hub).unwrap();
    assert!(
        text.contains("[global.labels]\nonly-projects = [") && text.contains("\"cafe\""),
        "{text}"
    );
    // The project's commit removes it there.
    assert_eq!(
        count(&hub.shop).parse::<u32>().unwrap(),
        shop_before.parse::<u32>().unwrap() + 1
    );
    assert!(!hub.shop.join(".agents/skills/labels").exists());
    let (_, _, page) = send(&hub, get(&hub, &location, true)).await;
    assert!(page.contains("Now used only in the projects you chose"));
    assert!(page.contains(r#"name="projects" value="cafe" checked"#));
}

#[tokio::test]
async fn an_invalid_placements_file_turns_the_switches_off_from_the_snapshot() {
    let hub = hub(&[".claude", ".codex"]).await;
    let file = hub.knowledge.join(PLACEMENTS);
    fs::create_dir_all(file.parent().unwrap()).unwrap();
    fs::write(&file, "[global.pdf-tools]\noff = [\"nobody\"]\n").unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "by hand"]);
    // A change reads the file fresh, so it is refused; and it drops the cached read.
    let (status, is_json, body) = send_json(
        &hub,
        post(
            &hub,
            "/skills/private/pdf-tools/agents",
            &[("csrf", &hub.csrf), ("agent", "codex"), ("on", "0")],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(is_json && body.contains("is invalid"), "{body}");
    let (_, _, page) = send(&hub, get(&hub, "/skills/private/pdf-tools", true)).await;
    assert!(
        page.contains("Switches are off until mixtape/placements.toml is fixed"),
        "problem shown"
    );
    assert!(switch(&page, "Codex uses pdf-tools").contains(" disabled"));
    let (_, _, list) = send(&hub, get(&hub, "/skills", true)).await;
    assert!(switch(&list, "Every agent uses pdf-tools").contains(" disabled"));
    let (_, _, drawer) = send(&hub, get(&hub, "/skills/private/pdf-tools/drawer", true)).await;
    assert!(drawer.contains("Switches are off until mixtape/placements.toml is fixed"));
}

/// With no page in between, one switch click must still change only that one skill, as
/// one commit of the placements file, and never more than the agents it names.
#[tokio::test]
async fn one_switch_click_changes_only_that_skill() {
    let hub = hub_with(&[".claude", ".codex"], 3).await;
    let before = head(&hub);
    for (agent, on) in [("all", "0"), ("codex", "1"), ("all", "1")] {
        let (status, _, body) = send(
            &hub,
            post(
                &hub,
                "/skills/private/pdf-tools/agents",
                &[
                    ("csrf", hub.csrf.as_str()),
                    ("agent", agent),
                    ("on", on),
                    ("back", "list"),
                ],
            ),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{agent} {on}: {body}");
        assert_eq!(
            git(
                &hub.knowledge,
                &["show", "--name-only", "--format=", "HEAD"]
            )
            .trim(),
            PLACEMENTS
        );
        let text = placements(&hub).unwrap_or_default();
        assert!(
            !text.contains("stock") && !text.contains("skill-"),
            "{text}"
        );
    }
    assert_eq!(
        git(
            &hub.knowledge,
            &["rev-list", "--count", &format!("{}..HEAD", before.trim())]
        )
        .trim(),
        "3"
    );
}

#[tokio::test]
async fn a_switchs_answer_carries_the_parts_of_the_page_it_changed() {
    let hub = hub(&[".claude", ".codex"]).await;
    let ids = "place-private--pdf-tools row-switch-private--pdf-tools marks-private--pdf-tools";
    let mut req = json(post(
        &hub,
        "/skills/private/pdf-tools/agents",
        &[
            ("csrf", &hub.csrf),
            ("agent", "codex"),
            ("on", "0"),
            ("back", "list"),
            ("scope", "global"),
        ],
    ));
    let h = req.headers_mut();
    h.insert("x-mixtape-page", "/skills".parse().unwrap());
    h.insert("x-mixtape-fragments", ids.parse().unwrap());
    h.insert("x-mixtape-open", "private/pdf-tools".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let done: serde_json::Value = serde_json::from_str(&body).unwrap();
    let fragments = done["fragments"].as_object().expect("fragments");
    // The drawer was asked for whole, so its switches are there, drawn after the change.
    let place = fragments["place-private--pdf-tools"].as_str().unwrap();
    assert!(
        place.starts_with(r#"<div class="place" id="place-private--pdf-tools">"#),
        "{place}"
    );
    assert!(place.ends_with("</div>"), "{place}");
    assert!(switch(place, "Codex uses pdf-tools").contains(r#"aria-checked="false""#));
    assert!(switch(place, "Claude uses pdf-tools").contains(r#"aria-checked="true""#));
    let row = fragments["row-switch-private--pdf-tools"].as_str().unwrap();
    assert!(
        row.starts_with("<form") && row.ends_with("</form>"),
        "{row}"
    );
    assert!(switch(row, "Every agent uses pdf-tools").contains(r#"aria-checked="false""#));
    assert!(
        fragments["marks-private--pdf-tools"]
            .as_str()
            .unwrap()
            .starts_with("<span")
    );

    // Only pages on this hub are drawn; anything else answers without fragments.
    let mut req = json(post(
        &hub,
        "/skills/private/pdf-tools/agents",
        &[
            ("csrf", &hub.csrf),
            ("agent", "codex"),
            ("on", "1"),
            ("back", "list"),
            ("scope", "global"),
        ],
    ));
    req.headers_mut().insert(
        "x-mixtape-page",
        "https://elsewhere.test/skills".parse().unwrap(),
    );
    req.headers_mut()
        .insert("x-mixtape-fragments", ids.parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(!body.contains("fragments"), "{body}");
}

#[tokio::test]
async fn a_closed_row_waits_for_its_drawer_and_the_drawer_comes_alone() {
    let hub = hub(&[".claude", ".codex"]).await;
    let (_, _, page) = send(&hub, get(&hub, "/skills", true)).await;
    let row = fragment(&page, r#"data-row="private/pdf-tools""#);
    assert!(
        row.contains(r#"data-drawer-src="/skills/private/pdf-tools/drawer?""#),
        "{row}"
    );
    assert!(
        row.contains(r#"href="/skills/private/pdf-tools">Open pdf-tools</a>"#),
        "{row}"
    );
    assert!(
        !row.contains("Claude uses pdf-tools"),
        "no drawer switches while closed"
    );
    assert!(
        row.contains("Every agent uses pdf-tools"),
        "the row's own switch stays"
    );
    // `?open=` still draws that row's drawer on the page.
    let (_, _, page) = send(&hub, get(&hub, "/skills?open=private/pdf-tools", true)).await;
    let row = fragment(&page, r#"data-row="private/pdf-tools""#);
    assert!(!row.contains("data-drawer-src"), "{row}");
    assert!(row.contains("Claude uses pdf-tools"), "{row}");
    // The drawer alone, as the list draws it for an open row.
    let (status, _, drawer) = send(
        &hub,
        get(&hub, "/skills/private/pdf-tools/drawer?scope=shop", true),
    )
    .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        drawer.starts_with(r#"<div class="drawer" id="drawer-private--pdf-tools">"#),
        "{drawer}"
    );
    assert!(switch(&drawer, "Claude uses pdf-tools").contains("<button"));
    assert!(drawer.contains(r#"name="scope" value="shop""#), "{drawer}");
    assert!(!drawer.contains("<html"), "{drawer}");
    let (status, ..) = send(&hub, get(&hub, "/skills/private/nothing/drawer", true)).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
}

/// The `<li>` holding `marker`.
fn fragment<'a>(page: &'a str, marker: &str) -> &'a str {
    let at = page.find(marker).unwrap_or_else(|| panic!("no {marker}"));
    let start = page[..at].rfind("<li").unwrap();
    let end = at + page[at..].find("\n</li>").unwrap();
    &page[start..end]
}

async fn delivered_local_project_hub() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    for marker in [".claude", ".codex"] {
        fs::create_dir_all(home.join(marker)).unwrap();
    }
    let knowledge = home.join("Knowledge");
    repo(&knowledge, &[("AGENTS.md", "# Rules\n")]);
    // Local project with NO `origin` remote and no `.claude/skills/labels` symlink yet.
    let shop = home.join("Projects/shop");
    repo(
        &shop,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".agents/skills/labels/SKILL.md",
                "---\ndescription: Print labels\n---\nBody\n",
            ),
        ],
    );
    crate::common::applied_update(&home.join("state"), &knowledge, ORIGIN, "test-hub");
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_mins(30)).unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let app = serve::hub(
        AppState::new(sources, "test-hub", Vec::new(), Some(writer)),
        LOGIN,
    );
    let mut hub = Hub {
        _tmp: tmp,
        knowledge,
        shop,
        app,
        cookie,
        csrf: String::new(),
    };
    let (_, _, page) = send(&hub, get(&hub, "/skills", true)).await;
    let marker = r#"name="mixtape-csrf" content=""#;
    let at = page.find(marker).unwrap() + marker.len();
    let end = at + page[at..].find('"').unwrap();
    page[at..end].clone_into(&mut hub.csrf);
    hub
}

#[tokio::test]
async fn project_skill_without_claude_link_shows_claude_off_and_links_on_toggle() {
    let hub = delivered_local_project_hub().await;

    // Home notice guides the user cleanly rather than a dead-end error.
    let (status, _, home_page) = send(&hub, get(&hub, "/", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        home_page.contains("isn&#39;t linked for Claude yet")
            || home_page.contains("isn&#x27;t linked for Claude yet"),
        "{home_page}"
    );
    assert!(!home_page.contains("Claude can&#39;t use"));
    assert!(!home_page.contains("Claude can&#x27;t use"));

    // On /skills?scope=shop with labels open: Claude switch is OFF (not contradictory ON),
    // row all-agents switch is OFF, and the inline note explains why.
    let (status, _, list) =
        send(&hub, get(&hub, "/skills?scope=shop&open=shop/labels", true)).await;
    assert_eq!(status, StatusCode::OK);
    let row = fragment(&list, r#"data-row="shop/labels""#);
    assert!(row.contains("Not in Claude"), "{row}");
    assert!(row.contains("Not linked for Claude yet"), "{row}");
    assert!(switch(row, "Claude uses labels").contains(r#"aria-checked="false""#));
    assert!(switch(row, "Codex uses labels").contains(r#"aria-checked="true""#));
    assert!(switch(row, "Every agent uses labels").contains(r#"aria-checked="false""#));
    assert!(row.contains("Not linked in .claude/skills yet (no git origin remote)"));

    // Turning Claude ON links .claude/skills/labels locally (even with no origin remote),
    // updates .git/info/exclude first, keeps git status clean, and returns fresh fragments
    // with Claude ON and zero `Not in Claude` badge.
    let mut req = json(post(
        &hub,
        "/skills/shop/labels/agents",
        &[
            ("csrf", &hub.csrf),
            ("agent", "claude-code"),
            ("on", "1"),
            ("back", "list"),
            ("scope", "shop"),
        ],
    ));
    let h = req.headers_mut();
    h.insert("x-mixtape-page", "/skills?scope=shop".parse().unwrap());
    h.insert(
        "x-mixtape-fragments",
        "place-shop--labels row-switch-shop--labels marks-shop--labels flag-shop--labels drawer-shop--labels"
            .parse()
            .unwrap(),
    );
    h.insert("x-mixtape-open", "shop/labels".parse().unwrap());
    let (status, _, body) = send(&hub, req).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let done: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(done["ok"], true, "{body}");
    assert!(
        !done["next"].as_str().unwrap().contains("unchanged=1"),
        "{body}"
    );

    let link = hub.shop.join(".claude/skills/labels");
    assert_eq!(
        fs::read_link(&link).unwrap(),
        PathBuf::from("../../.agents/skills/labels")
    );
    let exclude = fs::read_to_string(hub.shop.join(".git/info/exclude")).unwrap();
    assert!(exclude.contains("# mixtape:begin") && exclude.contains("/.claude/skills/labels"));
    assert_eq!(git(&hub.shop, &["status", "--porcelain"]), "");

    let fragments = done["fragments"].as_object().expect("fragments");
    let place = fragments["place-shop--labels"].as_str().unwrap();
    assert!(switch(place, "Claude uses labels").contains(r#"aria-checked="true""#));
    assert!(!place.contains("Not linked in .claude/skills yet"));
    assert!(
        !fragments["flag-shop--labels"]
            .as_str()
            .unwrap()
            .contains("Not in Claude")
    );
    assert!(
        switch(
            fragments["row-switch-shop--labels"].as_str().unwrap(),
            "Every agent uses labels"
        )
        .contains(r#"aria-checked="true""#)
    );
}

#[tokio::test]
async fn project_skill_claude_toggle_off_unlinks_and_updates_placements() {
    let hub = delivered_local_project_hub().await;
    let link = hub.shop.join(".claude/skills/labels");

    // Link first via toggling ON.
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/skills/shop/labels/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "claude-code"),
                ("on", "1"),
                ("back", "page"),
                ("scope", "shop"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        fs::read_link(&link).unwrap(),
        PathBuf::from("../../.agents/skills/labels")
    );

    // Turning Claude OFF writes placements.toml and cleanly unlinks + removes exclude entry.
    let (status, location, _) = send(
        &hub,
        post(
            &hub,
            "/skills/shop/labels/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "claude-code"),
                ("on", "0"),
                ("back", "page"),
                ("scope", "shop"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.starts_with("/skills/shop/labels?scope=shop&turned=off&agent=claude-code&saved="),
        "{location}"
    );
    let text = placements(&hub).unwrap();
    assert!(
        text.contains("[project.shop.labels]\noff = [\"claude-code\"]"),
        "{text}"
    );
    assert!(fs::symlink_metadata(&link).is_err());
    let exclude_after = fs::read_to_string(hub.shop.join(".git/info/exclude")).unwrap();
    assert!(!exclude_after.contains("/.claude/skills/labels"));

    // Detail page shows Claude OFF without the unlinked warning since it's intentionally off.
    let (_, _, detail) = send(&hub, get(&hub, &location, true)).await;
    assert!(switch(&detail, "Claude uses labels").contains(r#"aria-checked="false""#));
    assert!(!detail.contains("Not linked in .claude/skills yet"));

    // Turning Claude back ON removes the placement exception AND recreates the local link.
    let (status, ..) = send(
        &hub,
        post(
            &hub,
            "/skills/shop/labels/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "claude-code"),
                ("on", "1"),
                ("back", "page"),
                ("scope", "shop"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(!placements(&hub).unwrap().contains("labels"));
    assert_eq!(
        fs::read_link(&link).unwrap(),
        PathBuf::from("../../.agents/skills/labels")
    );
}

#[tokio::test]
async fn project_skill_claude_toggle_refuses_foreign_folder_without_overwriting() {
    let hub = hub(&[".claude", ".codex"]).await;
    let foreign = hub.shop.join(".claude/skills/labels");
    fs::create_dir_all(&foreign).unwrap();
    fs::write(foreign.join("notes.txt"), "keep me").unwrap();

    let (status, _, detail) = send(&hub, get(&hub, "/skills/shop/labels", true)).await;
    assert_eq!(status, StatusCode::OK);
    assert!(switch(&detail, "Claude uses labels").contains(r#"aria-checked="false""#));
    assert!(
        detail.contains("Blocked: .claude/skills/labels already exists."),
        "{detail}"
    );

    let before = head(&hub);
    let (status, is_json, body) = send_json(
        &hub,
        post(
            &hub,
            "/skills/shop/labels/agents",
            &[
                ("csrf", &hub.csrf),
                ("agent", "claude-code"),
                ("on", "1"),
                ("back", "page"),
                ("scope", "shop"),
            ],
        ),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(is_json, "{body}");
    assert!(
        body.contains(".claude/skills/labels already exists"),
        "{body}"
    );
    assert_eq!(
        fs::read_to_string(foreign.join("notes.txt")).unwrap(),
        "keep me"
    );
    assert_eq!(head(&hub), before);
}
