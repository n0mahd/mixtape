//! The hook editor and the Subagents pages over HTTP, against a temporary home, a real git
//! store and a signed-in test hub (decision "Hooks and subagents edited in the hub"):
//! every change is one Knowledge commit through `change`, Preview and refusals write
//! nothing, and a signed-out or cross-site post changes nothing.

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::catalog::HookManifest;
use mixtape_fs::Sources;
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

use crate::common::{git, urlencode};
use crate::serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const COOKIE: &str = "__Host-mixtape";

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"])
        .trim()
        .parse()
        .unwrap()
}

fn last_subject(dir: &Path) -> String {
    git(dir, &["log", "-1", "--format=%s"]).trim().to_owned()
}

struct Hub {
    _tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

const GUARD: &str = "description = \"Brought in\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\nreplaces = \"python3 ~/.claude/hooks/guard.py\"\nmachines = [\"test-hub\"]\n";
const REVIEWER: &str = "---\nname: reviewer\ndescription: Reviews diffs\ntools: [Read, Grep]\nmodel: opus\n---\nReview the diff.\n\n<script>alert(1)</script>\n";

/// A knowledge repo holding `store` and a home whose `~/.claude/agents` holds `outside`.
fn hub(store: &[(&str, &str)], outside: &[(&str, &str)]) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(&knowledge, &["config", "user.email", "test@example.com"]);
    write(&knowledge.join("AGENTS.md"), "# Rules\n");
    for (rel, text) in store {
        write(&knowledge.join(rel), text);
    }
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);
    for (file, text) in outside {
        write(&home.join(".claude/agents").join(file), text);
    }
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let writer = Writer::open(ORIGIN, &home.join("state"), Duration::from_secs(60)).unwrap();
    let cookie = writer.auth.sign_in("test-key", None);
    let mut h = HeaderMap::new();
    h.insert(
        header::COOKIE,
        format!("{COOKIE}={cookie}").parse().unwrap(),
    );
    let csrf = writer.auth.session(&h).unwrap().csrf;
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    Hub {
        _tmp: tmp,
        app: serve::hub(state, LOGIN),
        home,
        knowledge,
        cookie,
        csrf,
    }
}

/// Status, `Location` and body, with the HTML entities tests look for undone.
async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, String, String) {
    let res = hub.app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let location = res
        .headers()
        .get(header::LOCATION)
        .map_or_else(String::new, |v| v.to_str().unwrap().to_owned());
    let body = to_bytes(res.into_body(), 1 << 22).await.unwrap();
    let body = String::from_utf8_lossy(&body)
        .replace("&#39;", "'")
        .replace("&quot;", "\"")
        .replace("&#34;", "\"");
    (status, location, body)
}

async fn get_as(hub: &Hub, path: &str, signed_in: bool) -> (StatusCode, String, String) {
    let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
    if signed_in {
        req = req.header(header::COOKIE, format!("{COOKIE}={}", hub.cookie));
    }
    send(hub, req.body(Body::empty()).unwrap()).await
}

async fn get(hub: &Hub, path: &str) -> String {
    let (status, _, body) = get_as(hub, path, true).await;
    assert_eq!(status, StatusCode::OK, "{path}: {body}");
    body
}

/// A form post. `csrf: None` sends the session's token; `json` asks for the page
/// script's answer.
async fn post_with(
    hub: &Hub,
    path: &str,
    fields: &[(&str, &str)],
    signed_in: bool,
    csrf: Option<&str>,
    json: bool,
) -> (StatusCode, String, String) {
    let mut all = vec![("csrf", csrf.unwrap_or(&hub.csrf))];
    all.extend_from_slice(fields);
    let body: String = all
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&");
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if signed_in {
        req = req.header(header::COOKIE, format!("{COOKIE}={}", hub.cookie));
    }
    if json {
        req = req.header(header::ACCEPT, "application/json");
    }
    send(hub, req.body(Body::from(body)).unwrap()).await
}

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> (StatusCode, String, String) {
    post_with(hub, path, fields, true, None, false).await
}

// ---------------------------------------------------------------- the hook editor

fn hook_fields<'a>(name: &'a str, script: &'a str) -> Vec<(&'a str, &'a str)> {
    vec![
        ("name", name),
        ("description", "Stop rm -rf"),
        ("event", "pre-tool-use"),
        ("matcher", "Bash"),
        ("timeout", "10"),
        ("mode", "only"),
        ("agent-claude-code", "on"),
        ("run", "run.sh"),
        ("script", script),
    ]
}

const SCRIPT: &str = "#!/bin/sh\r\nexit 0\r\n";

#[tokio::test]
async fn new_hook_needs_a_session_and_is_offered_when_signed_in() {
    let hub = hub(&[], &[]);
    let (status, location, _) = get_as(&hub, "/hooks/new", false).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/signin?next=/hooks/new");
    let (_, _, signed_out) = get_as(&hub, "/hooks", false).await;
    assert!(!signed_out.contains("href=\"/hooks/new\""));

    let page = get(&hub, "/hooks").await;
    assert!(page.contains("href=\"/hooks/new\""), "{page}");
    let form = get(&hub, "/hooks/new").await;
    assert!(form.contains("<h1>New hook</h1>"));
    assert!(form.contains("name=\"event\" value=\"pre-tool-use\" checked"));
    assert!(form.contains("name=\"agent-claude-code\""));
    assert!(form.contains("name=\"intent\" value=\"preview\""));
    assert!(form.contains("#!/bin/sh"), "the starter script");
}

#[tokio::test]
async fn preview_shows_the_manifest_and_the_secret_check_and_saves_nothing() {
    let hub = hub(&[], &[]);
    let before = commits(&hub.knowledge);
    let mut fields = hook_fields("no-rm", SCRIPT);
    fields.push(("intent", "preview"));
    let (status, _, body) = post(&hub, "/hooks/new", &fields).await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert!(body.contains("data-check=\"clean\""), "{body}");
    assert!(body.contains("data-preview=\"manifest\""));
    assert!(body.contains("event = \"pre-tool-use\""));
    assert!(body.contains("harnesses = [\"claude-code\"]"));
    assert!(
        body.contains("value=\"no-rm\""),
        "the form keeps what was typed"
    );

    let leaky =
        "#!/bin/sh\ncurl -H \"Authorization: Bearer abcdef0123456789abcdef\" https://x.test\n";
    let mut fields = hook_fields("no-rm", leaky);
    fields.push(("intent", "preview"));
    let (status, _, body) = post(&hub, "/hooks/new", &fields).await;
    assert_eq!(status, StatusCode::OK);
    assert!(body.contains("data-check=\"problem\""), "{body}");
    assert!(
        body.contains("Line 2 of the script looks like a key"),
        "{body}"
    );

    assert_eq!(commits(&hub.knowledge), before);
    assert!(!hub.knowledge.join("hooks").exists());
}

#[tokio::test]
async fn creating_a_hook_is_one_commit_with_an_executable_script() {
    let hub = hub(&[], &[]);
    let (status, location, body) = post(&hub, "/hooks/new", &hook_fields("no-rm", SCRIPT)).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/hooks?saved=") && location.ends_with("#hook-global-no-rm"),
        "{location}"
    );
    assert_eq!(last_subject(&hub.knowledge), "Create hook no-rm in Mixtape");
    let modes: Vec<String> = git(&hub.knowledge, &["ls-files", "-s", "hooks/no-rm"])
        .lines()
        .map(|l| l[..6].to_owned())
        .collect();
    assert_eq!(
        modes,
        ["100644", "100755"],
        "hook.toml, then run.sh executable"
    );
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("hooks/no-rm/run.sh")).unwrap(),
        "#!/bin/sh\nexit 0\n"
    );
    let m: HookManifest =
        toml::from_str(&fs::read_to_string(hub.knowledge.join("hooks/no-rm/hook.toml")).unwrap())
            .unwrap();
    assert_eq!(m.matcher.as_deref(), Some("Bash"));
    assert_eq!(m.timeout, Some(10));

    let page = get(&hub, "/hooks").await;
    assert!(page.contains("id=\"hook-global-no-rm\""));
    assert!(page.contains("href=\"/hooks/global/no-rm/edit\""));

    // The name is taken now: the form comes back with the reason, nothing written.
    let before = commits(&hub.knowledge);
    let (status, _, body) = post(&hub, "/hooks/new", &hook_fields("no-rm", SCRIPT)).await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(body.contains("has a hook called no-rm already"), "{body}");
    assert!(body.contains("<form class=\"hook-form\""));
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn a_bad_or_leaky_hook_is_refused_and_the_page_script_gets_json() {
    let hub = hub(&[], &[]);
    let cases: [(Vec<(&str, &str)>, &str); 5] = [
        (
            hook_fields(
                "no-rm",
                "#!/bin/sh\nAPI_KEY=sk-live-0123456789abcdefABCDEF notify\n",
            ),
            "looks like a key",
        ),
        (hook_fields("no-rm", "exit 0\n"), "#! line"),
        (hook_fields("No RM", SCRIPT), "lowercase letters"),
        (
            {
                let mut f = hook_fields("no-rm", SCRIPT);
                f.retain(|(k, _)| *k != "agent-claude-code");
                f
            },
            "Pick at least one agent",
        ),
        (
            {
                let mut f = hook_fields("no-rm", SCRIPT);
                f.retain(|(k, _)| *k != "timeout");
                f.push(("timeout", "soon"));
                f
            },
            "whole number of seconds",
        ),
    ];
    for (fields, says) in cases {
        let (status, _, body) = post_with(&hub, "/hooks/new", &fields, true, None, true).await;
        assert_eq!(status, StatusCode::CONFLICT, "{says}: {body}");
        let err: serde_json::Value = serde_json::from_str(&body).unwrap();
        assert!(
            err["error"].as_str().unwrap().contains(says),
            "{says}: {body}"
        );
    }
    assert_eq!(commits(&hub.knowledge), 1);
    assert!(!hub.knowledge.join("hooks").exists());
}

#[tokio::test]
async fn a_matcher_for_an_event_without_tools_is_dropped() {
    let hub = hub(&[], &[]);
    let mut fields = hook_fields("on-stop", SCRIPT);
    fields.retain(|(k, _)| *k != "event" && *k != "mode");
    fields.push(("event", "stop"));
    fields.push(("mode", "all"));
    let (status, _, body) = post(&hub, "/hooks/new", &fields).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    let text = fs::read_to_string(hub.knowledge.join("hooks/on-stop/hook.toml")).unwrap();
    assert!(!text.contains("matcher"), "{text}");
    assert!(!text.contains("harnesses"), "Every agent: {text}");
}

#[tokio::test]
async fn editing_keeps_the_script_name_replaces_and_machines() {
    let hub = hub(
        &[
            ("hooks/guard/hook.toml", GUARD),
            ("hooks/guard/check.sh", "#!/bin/sh\nexit 1\n"),
        ],
        &[],
    );
    let form = get(&hub, "/hooks/global/guard/edit").await;
    assert!(form.contains("<h1>Edit guard</h1>"), "{form}");
    assert!(form.contains("value=\"Brought in\""));
    assert!(form.contains("exit 1"));
    assert!(form.contains("test-hub only"), "machines shown, not typed");
    assert!(form.contains("python3 ~/.claude/hooks/guard.py"));
    assert!(
        !form.contains("name=\"run\""),
        "the script's name isn't editable"
    );
    let base = form
        .split("name=\"base\" value=\"")
        .nth(1)
        .and_then(|r| r.split('"').next())
        .unwrap()
        .to_owned();

    let mut fields = hook_fields("ignored", "#!/bin/sh\nexit 0\n");
    fields.retain(|(k, _)| *k != "run" && *k != "description");
    fields.push(("run", "other.sh"));
    fields.push(("description", "Guard edited"));
    fields.push(("base", &base));
    let (status, _, body) = post(&hub, "/hooks/global/guard/edit", &fields).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(last_subject(&hub.knowledge), "Edit hook guard in Mixtape");
    let m: HookManifest =
        toml::from_str(&fs::read_to_string(hub.knowledge.join("hooks/guard/hook.toml")).unwrap())
            .unwrap();
    assert_eq!(m.description, "Guard edited");
    assert_eq!(m.run, "check.sh");
    assert_eq!(
        m.replaces.as_deref(),
        Some("python3 ~/.claude/hooks/guard.py")
    );
    assert_eq!(m.machines, Some(vec!["test-hub".to_owned()]));
    assert!(!hub.knowledge.join("hooks/guard/other.sh").exists());
    assert!(git(&hub.knowledge, &["ls-files", "-s", "hooks/guard/check.sh"]).starts_with("100755"));

    // The base it was opened with is stale now.
    let before = commits(&hub.knowledge);
    let (status, _, body) = post(&hub, "/hooks/global/guard/edit", &fields).await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(body.contains("changed since you opened it"), "{body}");
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn only_global_hooks_open_in_the_editor() {
    let hub = hub(
        &[
            ("hooks/guard/hook.toml", GUARD),
            ("hooks/guard/check.sh", "#!/bin/sh\n"),
        ],
        &[],
    );
    let (status, _, _) = get_as(&hub, "/hooks/my-project/guard/edit", true).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
    let (status, _, _) = get_as(&hub, "/hooks/global/missing/edit", true).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    let (status, _, _) = post(&hub, "/hooks/my-project/guard/edit", &[]).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn hook_changes_need_a_session_and_its_csrf_token() {
    let hub = hub(&[], &[]);
    let fields = hook_fields("no-rm", SCRIPT);
    let (status, _, _) = post_with(&hub, "/hooks/new", &fields, false, None, false).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, _, _) = post_with(
        &hub,
        "/hooks/new",
        &fields,
        true,
        Some("not-the-token"),
        false,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let mut preview = fields.clone();
    preview.push(("intent", "preview"));
    let (status, _, _) = post_with(&hub, "/hooks/new", &preview, false, None, false).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "Preview needs a session too");
    assert_eq!(commits(&hub.knowledge), 1);
}

// ---------------------------------------------------------------- subagents

const PLANNER: &str = "---\nname: planner\ndescription: Plans work\n---\nPlan.\n";

#[tokio::test]
#[allow(clippy::too_many_lines)] // covers both off and on states for Subagents
async fn the_subagents_page_lists_mixtape_s_and_this_machine_s() {
    let theirs = "---\nname: reviewer\ndescription: Mine\n---\nMy way.\n";
    let hub = hub(
        &[
            ("agents/reviewer.md", REVIEWER),
            ("agents/broken.md", "no frontmatter\n"),
            (
                "agents/same.md",
                "---\nname: same\ndescription: s\n---\nS.\n",
            ),
        ],
        &[
            ("planner.md", PLANNER),
            ("reviewer.md", theirs),
            ("same.md", "---\nname: same\ndescription: s\n---\nS.\n"),
            ("Odd Name.md", "---\nname: x\ndescription: d\n---\n"),
        ],
    );
    // Off by default: hidden from nav rail and Home tiles; /subagents shows off-state page.
    let skills_off = get(&hub, "/skills").await;
    assert!(
        !skills_off.contains(r#"href="/subagents" title="Subagents""#),
        "Subagents hidden from nav while off"
    );
    let home_off = get(&hub, "/").await;
    assert!(
        !home_off.contains(r#"href="/subagents""#),
        "Subagents hidden from Home while off"
    );
    let off_page = get(&hub, "/subagents").await;
    assert!(off_page.contains("Subagents are off"), "{off_page}");
    assert!(
        off_page.contains("action=\"/settings/subagents\"")
            && off_page.contains("Turn on Subagents"),
        "signed-in off page offers a one-click Turn on button"
    );
    assert!(
        off_page.contains("title-stripe stripe-subagents"),
        "off page still wears the indigo title stripe"
    );
    let (_, _, signed_out_off) = get_as(&hub, "/subagents", false).await;
    assert!(signed_out_off.contains("Sign in") && !signed_out_off.contains("Turn on Subagents"));

    // Turn Subagents on via Settings toggle.
    let (status, location, body) = post(
        &hub,
        "/settings/subagents",
        &[("mode", "on"), ("next", "/subagents")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(location, "/subagents");

    // On: appears in nav immediately below MCP (before Machines) and on Home right after MCP.
    let skills = get(&hub, "/skills").await;
    let mcp_at = skills.find(r#"href="/mcp" title="MCP""#).unwrap();
    let sub_at = skills
        .find(r#"href="/subagents" title="Subagents""#)
        .unwrap();
    let machines_at = skills.find(r#"href="/machines" title="Machines""#).unwrap();
    assert!(
        mcp_at < sub_at && sub_at < machines_at,
        "Subagents sits immediately below MCP and before Machines"
    );
    let home = get(&hub, "/").await;
    let home_mcp = home.find(r#"href="/mcp""#).unwrap();
    let home_sub = home.find(r#"href="/subagents""#).unwrap();
    assert!(home_mcp < home_sub, "Home Subagents tile sits after MCP");

    let page = get(&hub, "/subagents").await;
    assert!(page.contains("<h1>Subagents</h1>"));
    assert!(
        page.contains("stripe-subagents"),
        "top-level section wears the indigo stripe"
    );
    assert!(
        page.contains(r#"id="subagents-filter""#),
        "live filter shown when subagents list is non-empty"
    );
    assert!(page.contains("3 in Mixtape · 4 outside"), "{page}");
    assert!(page.contains("href=\"/subagents/reviewer\""));
    assert!(page.contains("Reviews diffs"));
    assert!(
        page.contains("Start it with a frontmatter block"),
        "broken is listed with why"
    );
    for state in ["new", "differs", "same", "blocked"] {
        assert!(page.contains(&format!("data-state=\"{state}\"")), "{state}");
    }
    assert!(page.contains("href=\"/subagents/new\""));
    assert!(
        page.contains("/import/subagent/compare?key=subagent%3A~/.claude/agents/reviewer.md"),
        "{page}"
    );

    let (_, _, signed_out) = get_as(&hub, "/subagents", false).await;
    assert!(!signed_out.contains("href=\"/subagents/new\""));
    assert!(!signed_out.contains("action=\"/import/subagent\""));

    // Turn back off: hidden again cleanly without touching files.
    let (status, location, _) = post(&hub, "/settings/subagents", &[("mode", "off")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/settings#subagents");
    assert!(get(&hub, "/subagents").await.contains("Subagents are off"));
    assert!(hub.knowledge.join("agents/reviewer.md").exists());
}

#[tokio::test]
async fn a_subagent_page_shows_its_prompt_sanitised_and_its_fields() {
    let hub = hub(&[("agents/reviewer.md", REVIEWER)], &[]);
    let page = get(&hub, "/subagents/reviewer").await;
    assert!(page.contains(r#"<h1 class="detail-title">reviewer</h1>"#));
    assert!(page.contains("class=\"lede\">Reviews diffs</p>"));
    assert!(page.contains("Review the diff."));
    assert!(!page.contains("<script>alert(1)</script>"), "{page}");
    assert!(page.contains("<dt>tools</dt><dd>Read, Grep</dd>"));
    assert!(page.contains("<dt>model</dt><dd>opus</dd>"));
    assert!(page.contains("href=\"/subagents/reviewer/edit\""));
    assert!(page.contains("action=\"/subagents/reviewer/delete\""));
    let (status, _, _) = get_as(&hub, "/subagents/nobody", true).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
    let (status, _, _) = get_as(&hub, "/subagents/Not..A..Slug", true).await;
    assert_eq!(status, StatusCode::NOT_FOUND);
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // one subagent's whole life, create to delete
async fn new_edit_and_delete_are_one_commit_each() {
    let hub = hub(&[], &[]);
    let (status, location, _) = get_as(&hub, "/subagents/new", false).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(location, "/signin?next=/subagents/new");
    assert!(
        get(&hub, "/subagents/new")
            .await
            .contains("<h1>New subagent</h1>")
    );

    let (status, location, body) = post(
        &hub,
        "/subagents/new",
        &[("name", "helper"), ("description", "Helps with \"things\"")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/subagents/helper?saved="),
        "{location}"
    );
    assert_eq!(
        last_subject(&hub.knowledge),
        "Create subagent helper in Mixtape"
    );
    let text = fs::read_to_string(hub.knowledge.join("agents/helper.md")).unwrap();
    assert!(
        text.starts_with("---\nname: helper\ndescription: \"Helps with \\\"things\\\"\"\n---\n"),
        "{text}"
    );

    for (name, says) in [
        ("helper", "already"),
        ("new", "reserved"),
        ("Bad Name", "lowercase letters"),
    ] {
        let (status, _, body) = post(
            &hub,
            "/subagents/new",
            &[("name", name), ("description", "d")],
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{name}");
        assert!(body.contains(says), "{name}: {body}");
    }

    let form = get(&hub, "/subagents/helper/edit").await;
    assert!(form.contains("<h1>Edit helper</h1>"));
    let base = form
        .split("name=\"base\" value=\"")
        .nth(1)
        .and_then(|r| r.split('"').next())
        .unwrap()
        .to_owned();
    // A header that doesn't name the file is refused, with the text kept in the form.
    let (status, _, body) = post(
        &hub,
        "/subagents/helper/edit",
        &[
            ("base", &base),
            ("text", "---\nname: other\ndescription: d\n---\n"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(
        body.contains("frontmatter name (other) must match its file name (helper.md)"),
        "{body}"
    );
    assert!(body.contains("name: other"));

    let edited =
        "---\r\nname: helper\r\ndescription: Helps\r\nmodel: sonnet\r\n---\r\nNew prompt.\r\n";
    let (status, _, body) = post(
        &hub,
        "/subagents/helper/edit",
        &[("base", &base), ("text", edited)],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(
        last_subject(&hub.knowledge),
        "Edit subagent helper in Mixtape"
    );
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("agents/helper.md")).unwrap(),
        "---\nname: helper\ndescription: Helps\nmodel: sonnet\n---\nNew prompt.\n"
    );
    let (status, _, body) = post(
        &hub,
        "/subagents/helper/edit",
        &[("base", &base), ("text", edited)],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(body.contains("changed since you opened it"), "{body}");

    let (status, location, _) = post(&hub, "/subagents/helper/delete", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.starts_with("/subagents?done=subagent-deleted&saved="),
        "{location}"
    );
    assert_eq!(
        last_subject(&hub.knowledge),
        "Delete subagent helper in Mixtape"
    );
    assert!(!hub.knowledge.join("agents/helper.md").exists());
    assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");
}

#[tokio::test]
#[allow(clippy::too_many_lines)] // one machine's outside subagents, each way out
async fn bring_in_compare_take_theirs_and_leave_outside() {
    let theirs = "---\nname: reviewer\ndescription: Mine\n---\nMy way.\n";
    let hub = hub(
        &[("agents/reviewer.md", REVIEWER)],
        &[
            ("planner.md", PLANNER),
            ("reviewer.md", theirs),
            ("scratch.md", "---\nname: scratch\ndescription: d\n---\n"),
        ],
    );
    let key = |f: &str| format!("subagent:~/.claude/agents/{f}");

    let (status, location, body) =
        post(&hub, "/import/subagent", &[("key", &key("planner.md"))]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/subagents/planner?saved="),
        "{location}"
    );
    assert_eq!(
        last_subject(&hub.knowledge),
        "Bring subagent planner into Mixtape from ~/.claude/agents/planner.md"
    );
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("agents/planner.md")).unwrap(),
        PLANNER
    );

    // A clash is compared first; bringing it in without taking theirs is refused.
    let (status, _, body) = post_with(
        &hub,
        "/import/subagent",
        &[("key", &key("reviewer.md"))],
        true,
        None,
        true,
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(body.contains("Compare them"), "{body}");
    let compare = get(
        &hub,
        "/import/subagent/compare?key=subagent%3A~%2F.claude%2Fagents%2Freviewer.md",
    )
    .await;
    assert!(compare.contains("<h1>Compare reviewer</h1>"));
    assert!(compare.contains("My way."));
    assert!(compare.contains("Review the diff."));
    assert!(compare.contains("action=\"/import/subagent\""));
    assert!(compare.contains("name=\"theirs\" value=\"1\""));
    let (status, _, body) = post(
        &hub,
        "/import/subagent",
        &[("key", &key("reviewer.md")), ("theirs", "1")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("agents/reviewer.md")).unwrap(),
        theirs
    );
    // Both are exact copies now: nothing to bring in, and no compare page.
    let before = commits(&hub.knowledge);
    let (status, location, _) =
        post(&hub, "/import/subagent", &[("key", &key("planner.md"))]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.contains("unchanged=1"), "{location}");
    assert_eq!(commits(&hub.knowledge), before);
    let (status, _, _) = get_as(
        &hub,
        "/import/subagent/compare?key=subagent%3A~%2F.claude%2Fagents%2Freviewer.md",
        true,
    )
    .await;
    assert_eq!(status, StatusCode::NOT_FOUND);

    let (status, location, body) = post(
        &hub,
        "/import/subagent/keep",
        &[("key", &key("scratch.md"))],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/subagents?done=kept"), "{location}");
    assert_eq!(
        last_subject(&hub.knowledge),
        "Leave ~/.claude/agents/scratch.md outside Mixtape"
    );
    let placements = fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
    assert!(
        placements.contains("subagent:~/.claude/agents/scratch.md"),
        "{placements}"
    );
    let (status, _, _) = post(&hub, "/settings/subagents", &[("mode", "on")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let page = get(&hub, "/subagents").await;
    assert!(
        !page.contains(&key("scratch.md")),
        "kept ones aren't offered"
    );
    assert!(page.contains("1 more left outside by choice"), "{page}");
    // The original files on this machine are never touched by the hub.
    assert_eq!(
        fs::read_to_string(hub.home.join(".claude/agents/planner.md")).unwrap(),
        PLANNER
    );

    let (status, _, body) = post_with(
        &hub,
        "/import/subagent",
        &[("key", &key("gone.md"))],
        true,
        None,
        true,
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert!(body.contains("isn't outside Mixtape any more"), "{body}");
}

#[tokio::test]
async fn subagent_changes_need_a_session_and_its_csrf_token() {
    let hub = hub(
        &[("agents/reviewer.md", REVIEWER)],
        &[("planner.md", PLANNER)],
    );
    let key = "subagent:~/.claude/agents/planner.md";
    for (path, fields) in [
        ("/settings/subagents", vec![("mode", "on")]),
        ("/subagents/new", vec![("name", "x"), ("description", "d")]),
        (
            "/subagents/reviewer/edit",
            vec![("base", "x"), ("text", REVIEWER)],
        ),
        ("/subagents/reviewer/delete", vec![]),
        ("/import/subagent", vec![("key", key)]),
        ("/import/subagent/keep", vec![("key", key)]),
    ] {
        let (status, _, _) = post_with(&hub, path, &fields, false, None, false).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{path} signed out");
        let (status, _, _) = post_with(&hub, path, &fields, true, Some("wrong"), false).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{path} bad token");
    }
    assert_eq!(commits(&hub.knowledge), 1);
}

#[tokio::test]
async fn plain_english_copy_on_hooks_and_subagents_hides_jargon() {
    let hub = hub(&[], &[("planner.md", PLANNER)]);
    let hooks_page = get(&hub, "/hooks").await;
    assert!(
        hooks_page.contains("Add a hook using the button above"),
        "{hooks_page}"
    );
    assert!(
        hooks_page.contains("Advanced: file format (hook.toml)"),
        "{hooks_page}"
    );

    let (status, _, _) = post(&hub, "/settings/subagents", &[("mode", "on")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let subagents_page = get(&hub, "/subagents").await;
    assert!(
        subagents_page.contains("Mixtape keeps it synced across your machines"),
        "{subagents_page}"
    );
    assert!(
        !subagents_page.contains("mxtp then links"),
        "{subagents_page}"
    );

    // Preview on /hooks/new uses plain "Hook configuration" label.
    let (status, _, preview) = post(
        &hub,
        "/hooks/new",
        &[
            ("name", "guard"),
            ("description", "Check bash"),
            ("event", "pre-tool-use"),
            ("matcher", "Bash"),
            ("mode", "all"),
            ("run", "run.sh"),
            ("script", "#!/bin/sh\nexit 0\n"),
            ("intent", "preview"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{preview}");
    assert!(preview.contains("Hook configuration"), "{preview}");
}

#[tokio::test]
async fn hooks_can_be_paused_and_re_enabled_from_ui_and_edit_preserves_state() {
    let hub = hub(
        &[
            (
                "hooks/guard/hook.toml",
                "description = \"Check bash\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\n",
            ),
            ("hooks/guard/run.sh", "#!/bin/sh\necho ok\n"),
        ],
        &[],
    );

    // Signed out / bad CSRF refused on /enabled.
    let (status, _, _) = post_with(
        &hub,
        "/hooks/global/guard/enabled",
        &[("on", "0")],
        false,
        None,
        false,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let (status, _, _) = post_with(
        &hub,
        "/hooks/global/guard/enabled",
        &[("on", "0")],
        true,
        Some("wrong"),
        false,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    // Pause via JSON optimistic endpoint (returns JSON with ok: true).
    let (status, _, body) = post_with(
        &hub,
        "/hooks/global/guard/enabled",
        &[("on", "0"), ("back", "/hooks#hook-global-guard")],
        true,
        None,
        true,
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    let j: serde_json::Value = serde_json::from_str(&body).unwrap();
    assert_eq!(j["ok"], true, "{j}");

    let toml = fs::read_to_string(hub.knowledge.join("hooks/guard/hook.toml")).unwrap();
    assert!(toml.contains("enabled = false\n"), "{toml}");
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("hooks/guard/run.sh")).unwrap(),
        "#!/bin/sh\necho ok\n"
    );

    // /hooks shows Paused badge, muted drawer note, and switch aria-checked="false".
    let page = get(&hub, "/hooks").await;
    assert!(page.contains("badge-muted\">Paused</span>"), "{page}");
    assert!(
        page.contains("Paused — kept in Mixtape, not installed on machines."),
        "{page}"
    );
    assert!(page.contains("aria-checked=\"false\""), "{page}");

    // Edit form preserves paused state (checkbox unchecked) and editing description keeps enabled = false.
    let edit_page = get(&hub, "/hooks/global/guard/edit").await;
    assert!(edit_page.contains("name=\"has_enabled\""), "{edit_page}");
    let base = mixtape_fs::hook_files::read(
        &hub.knowledge,
        &mixtape_core::kernel::Slug::new("guard").unwrap(),
    )
    .unwrap()
    .base;
    let (status, _, _) = post(
        &hub,
        "/hooks/global/guard/edit",
        &[
            ("base", &base),
            ("description", "Check bash updated"),
            ("event", "pre-tool-use"),
            ("matcher", "Bash"),
            ("timeout", "10"),
            ("mode", "all"),
            ("has_enabled", "1"),
            ("script", "#!/bin/sh\necho ok\n"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let m: HookManifest =
        toml::from_str(&fs::read_to_string(hub.knowledge.join("hooks/guard/hook.toml")).unwrap())
            .unwrap();
    assert!(!m.enabled, "editing a paused hook must keep it paused");
    assert_eq!(m.description, "Check bash updated");

    // Re-enable via plain form POST redirect.
    let (status, loc, _) = post(
        &hub,
        "/hooks/global/guard/enabled",
        &[("on", "1"), ("back", "/hooks#hook-global-guard")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(loc.contains("/hooks?"), "{loc}");
    let toml = fs::read_to_string(hub.knowledge.join("hooks/guard/hook.toml")).unwrap();
    assert!(!toml.contains("enabled"), "{toml}");
    let page = get(&hub, "/hooks").await;
    assert!(!page.contains("badge-muted\">Paused</span>"), "{page}");
    assert!(page.contains("aria-checked=\"true\""), "{page}");
}
