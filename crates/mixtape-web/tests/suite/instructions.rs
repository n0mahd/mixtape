//! The Instructions page's changes, over HTTP against a signed-in test hub with real git
//! repos: Use Global instead, CLAUDE.md to AGENTS.md (move and merge), Move to Global, Copy
//! to this project, a new CLAUDE.local.md, Claude's AGENTS.md option, and the refusals.

use std::fs;
use std::ops::Deref;
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::Body;
use axum::http::{Request, StatusCode, header};

use crate::common::{LOGIN, TestHub, git, write};

struct Hub {
    inner: TestHub,
    project: PathBuf,
}

impl Deref for Hub {
    type Target = TestHub;
    fn deref(&self) -> &TestHub {
        &self.inner
    }
}

const GLOBAL: &str = "# Global\n\nBe brief.\n";

fn hub(project_files: &[(&str, &str)]) -> Hub {
    hub_with(project_files, false)
}

/// `applied`: the hub's own machine has applied an update with everything saved.
fn hub_with(project_files: &[(&str, &str)], applied: bool) -> Hub {
    let mut builder = TestHub::builder()
        .first_run(Duration::ZERO)
        .knowledge_repo(&[("AGENTS.md", GLOBAL)])
        .project("shop", project_files);
    // Agents on the hub's machine: Codex with its own file, Claude importing Global.
    let home = builder.home().to_path_buf();
    let knowledge = builder.knowledge().to_path_buf();
    let project = home.join("Projects/shop");
    write(&home.join(".codex/AGENTS.md"), "Use rg.\n");
    write(
        &home.join(".claude/CLAUDE.md"),
        &format!("@{}\n", knowledge.join("AGENTS.md").display()),
    );
    if applied {
        builder = builder.applied_update();
    }
    Hub {
        inner: builder.build(),
        project,
    }
}

struct Res {
    status: StatusCode,
    location: String,
    body: String,
}

async fn send(hub: &Hub, req: Request<Body>) -> Res {
    let r = hub.inner.send(req).await;
    Res {
        status: r.status,
        location: r.location(),
        // Askama escapes apostrophes; the assertions read the text as shown.
        body: r.text().replace("&#39;", "'"),
    }
}

async fn get(hub: &Hub, path: &str) -> Res {
    send(hub, hub.req_get(path)).await
}

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)], signed_in: bool) -> Res {
    send(hub, hub.req_form_raw(path, fields, signed_in)).await
}

fn base_of(page: &str) -> String {
    let key = r#"name="base" value=""#;
    let at = page.find(key).expect("a base field") + key.len();
    page[at..at + 32].to_owned()
}

/// Opens the confirmation and posts it as shown.
async fn confirm(hub: &Hub, path: &str, extra: &[(&str, &str)]) -> Res {
    let page = get(hub, path).await;
    assert_eq!(page.status, StatusCode::OK, "{path}: {}", page.body);
    let base = base_of(&page.body);
    let mut fields = vec![("csrf", hub.csrf.as_str()), ("base", base.as_str())];
    fields.extend_from_slice(extra);
    post(hub, path, &fields, true).await
}

fn read(p: &Path) -> String {
    fs::read_to_string(p).unwrap()
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"])
        .trim()
        .parse()
        .unwrap()
}

fn assert_committed(res: &Res) {
    assert_eq!(res.status, StatusCode::SEE_OTHER, "{}", res.body);
    assert!(res.location.contains("saved="), "{}", res.location);
}

#[tokio::test]
async fn pages_show_who_reads_each_file() {
    let h = hub(&[("CLAUDE.md", "# Shop\n"), ("AGENTS.md", "# Shop agents\n")]);
    let list = get(&h, "/instructions").await;
    assert_eq!(list.status, StatusCode::OK);
    assert!(list.body.contains("Agents' own files"), "{}", list.body);
    assert!(list.body.contains("/instructions/global/codex/use-global"));
    assert!(
        !list.body.contains("Not read by"),
        "nothing has been sent yet: {}",
        list.body
    );
    assert!(list.body.contains("Claude Code reads a project"));
    assert!(!list.body.contains(" style=\""));

    let project = get(&h, "/instructions?scope=shop").await;
    assert!(
        project
            .body
            .contains("/instructions/shop/AGENTS.md/from-global")
    );
    assert!(project.body.contains("New CLAUDE.local.md"));

    let detail = get(&h, "/instructions/shop/AGENTS.md").await;
    assert_eq!(detail.status, StatusCode::OK);
    assert!(
        detail.body.contains("skips it while CLAUDE.md is there"),
        "Claude's default skips AGENTS.md: {}",
        detail.body
    );
    assert!(detail.body.contains("Move to Global"));
    let claude = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert!(claude.body.contains("Merge into AGENTS.md"));
    assert!(
        claude.body.contains("/instructions/shop/CLAUDE.md/edit"),
        "the editor stays"
    );
    let global = get(&h, "/instructions/global/AGENTS.md").await;
    assert!(
        global
            .body
            .contains("reads it through ~/.claude/CLAUDE.md's import"),
        "{}",
        global.body
    );
    assert!(
        global.body.contains("uses its own ~/.codex/AGENTS.md"),
        "{}",
        global.body
    );
    // The editor route still wins over the change routes.
    assert_eq!(
        get(&h, "/instructions/global/AGENTS.md/edit").await.status,
        StatusCode::OK
    );
    assert_eq!(
        get(&h, "/instructions/shop/README.md").await.status,
        StatusCode::NOT_FOUND
    );
}

#[tokio::test]
async fn once_applied_an_agent_that_skips_global_is_flagged() {
    let h = hub_with(&[("AGENTS.md", "# Shop agents\n")], true);
    let list = get(&h, "/instructions").await;
    assert!(
        list.body.contains("Not read by Codex"),
        "Codex has its own file: {}",
        list.body
    );
}

#[tokio::test]
async fn use_global_instead_adds_the_agents_text_to_global() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    let page = get(&h, "/instructions/global/codex/use-global").await;
    assert!(
        page.body.contains("Use rg."),
        "the text is shown: {}",
        page.body
    );
    assert!(page.body.contains("git can undo it"));
    let before = commits(&h.knowledge);
    let res = confirm(&h, "/instructions/global/codex/use-global", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.knowledge.join("AGENTS.md")),
        format!("{GLOBAL}\n<!-- mixtape: from ~/.codex/AGENTS.md -->\n\nUse rg.\n")
    );
    assert_eq!(commits(&h.knowledge), before + 1);
    // The hub leaves the machine's file to mxtp.
    assert_eq!(read(&h.home.join(".codex/AGENTS.md")), "Use rg.\n");
    // Again: Global holds it all now, so nothing more is added.
    let again = confirm(&h, "/instructions/global/codex/use-global", &[]).await;
    assert!(again.location.contains("unchanged=1"), "{}", again.location);
}

#[tokio::test]
async fn claude_md_becomes_agents_md() {
    let h = hub(&[("CLAUDE.md", "# Shop\nShip on Fridays.\n")]);
    let page = get(&h, "/instructions/shop/CLAUDE.md/to-agents").await;
    assert!(page.body.contains("Make it AGENTS.md"));
    assert!(
        !page.body.contains("Also let Claude"),
        "Claude reads AGENTS.md without CLAUDE.md"
    );
    let res = confirm(&h, "/instructions/shop/CLAUDE.md/to-agents", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.project.join("AGENTS.md")),
        "# Shop\nShip on Fridays.\n"
    );
    assert!(!h.project.join("CLAUDE.md").exists());
    assert_eq!(commits(&h.project), 2);
    assert_eq!(git(&h.project, &["status", "--porcelain"]), "");
}

#[tokio::test]
async fn claude_md_merges_into_agents_md_and_can_turn_claudes_option_on() {
    let h = hub(&[
        ("AGENTS.md", "# Shop\n"),
        ("CLAUDE.md", "@AGENTS.md\nRun the tests.\n"),
        (".gitignore", "CLAUDE.local.md\n"),
    ]);
    fs::write(h.project.join("CLAUDE.local.md"), "Mine.\n").unwrap();
    let page = get(&h, "/instructions/shop/CLAUDE.md/to-agents").await;
    assert!(
        page.body.contains("while CLAUDE.local.md is there"),
        "Claude would still skip AGENTS.md: {}",
        page.body
    );
    let res = confirm(
        &h,
        "/instructions/shop/CLAUDE.md/to-agents",
        &[("claude", "1")],
    )
    .await;
    assert_committed(&res);
    assert_eq!(
        read(&h.project.join("AGENTS.md")),
        "# Shop\n\n<!-- mixtape: from CLAUDE.md -->\n\nRun the tests.\n",
        "the import of AGENTS.md itself isn't carried over"
    );
    assert!(!h.project.join("CLAUDE.md").exists());
    assert!(
        read(&h.knowledge.join("mixtape/placements.toml"))
            .contains("claude-reads-agents-md = \"alongside\""),
    );
    assert_eq!(git(&h.knowledge, &["status", "--porcelain"]), "");
}

#[tokio::test]
async fn move_to_global_and_copy_to_this_project() {
    let h = hub(&[("AGENTS.md", "# Shop\nUse pnpm.\n")]);
    let res = confirm(&h, "/instructions/shop/AGENTS.md/to-global", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.knowledge.join("AGENTS.md")),
        format!("{GLOBAL}\n<!-- mixtape: from shop/AGENTS.md -->\n\n# Shop\nUse pnpm.\n")
    );
    assert!(!h.project.join("AGENTS.md").exists());
    assert_eq!((commits(&h.knowledge), commits(&h.project)), (2, 2));

    // Copy: Global's text into the project's (now missing) AGENTS.md; Global stays.
    let global = read(&h.knowledge.join("AGENTS.md"));
    let res = confirm(&h, "/instructions/shop/AGENTS.md/from-global", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.project.join("AGENTS.md")),
        format!("<!-- mixtape: from Global AGENTS.md -->\n\n{global}")
    );
    assert_eq!(read(&h.knowledge.join("AGENTS.md")), global);
}

#[tokio::test]
async fn a_new_claude_local_md_is_kept_out_of_git() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    fs::write(h.project.join(".git/info/exclude"), "*.swp\n").unwrap();
    let page = get(&h, "/instructions/shop/CLAUDE.local.md/create").await;
    assert!(page.body.contains("git can't undo it"), "{}", page.body);
    let res = post(
        &h,
        "/instructions/shop/CLAUDE.local.md/create",
        &[("csrf", &h.csrf), ("text", "Only mine.\r\n")],
        true,
    )
    .await;
    assert_eq!(res.status, StatusCode::SEE_OTHER, "{}", res.body);
    assert!(res.location.ends_with("?local=1"), "{}", res.location);
    assert_eq!(read(&h.project.join("CLAUDE.local.md")), "Only mine.\n");
    assert_eq!(
        read(&h.project.join(".git/info/exclude")),
        "*.swp\n# mixtape:begin\n/CLAUDE.local.md\n# mixtape:end\n"
    );
    assert_eq!(git(&h.project, &["status", "--porcelain"]), "");
    assert_eq!(commits(&h.project), 1);
    let detail = get(&h, &res.location).await;
    assert!(detail.body.contains("kept out of git"), "{}", detail.body);
    assert!(detail.body.contains("Only mine."));
    assert!(
        !detail.body.contains("CLAUDE.local.md/edit"),
        "not in git, so no editor"
    );

    // Moving it to Global: Global's commit first, then the file goes.
    let res = confirm(&h, "/instructions/shop/CLAUDE.local.md/to-global", &[]).await;
    assert_committed(&res);
    assert!(read(&h.knowledge.join("AGENTS.md")).contains("Only mine."));
    assert!(!h.project.join("CLAUDE.local.md").exists());

    // A new file that already exists is refused.
    let res = post(
        &h,
        "/instructions/shop/AGENTS.md/create",
        &[("csrf", &h.csrf), ("text", "x")],
        true,
    )
    .await;
    assert_eq!(res.status, StatusCode::BAD_REQUEST, "{}", res.body);
}

#[tokio::test]
async fn claudes_option_is_stored_for_every_machine() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    let res = post(
        &h,
        "/instructions/claude-agents-md",
        &[("csrf", &h.csrf), ("value", "never")],
        true,
    )
    .await;
    assert_committed(&res);
    assert!(
        read(&h.knowledge.join("mixtape/placements.toml"))
            .contains("claude-reads-agents-md = \"never\"")
    );
    let list = get(&h, "/instructions").await;
    assert!(
        list.body.contains(r#"<option value="never" selected>"#),
        "{}",
        list.body
    );
    let bad = post(
        &h,
        "/instructions/claude-agents-md",
        &[("csrf", &h.csrf), ("value", "sometimes")],
        true,
    )
    .await;
    assert_eq!(bad.status, StatusCode::BAD_REQUEST);
}

#[tokio::test]
async fn refusals_change_nothing() {
    let h = hub(&[("AGENTS.md", "# Shop\n"), ("CLAUDE.md", "Rules.\n")]);
    let path = "/instructions/shop/CLAUDE.md/to-agents";

    // No session, or a stale CSRF token.
    let page = get(&h, path).await;
    let base = base_of(&page.body);
    let res = post(&h, path, &[("csrf", &h.csrf), ("base", &base)], false).await;
    assert_eq!(res.status, StatusCode::FORBIDDEN);
    let res = post(&h, path, &[("csrf", "nope"), ("base", &base)], true).await;
    assert_eq!(res.status, StatusCode::FORBIDDEN);

    // The file changed since the confirmation was shown.
    fs::write(h.project.join("CLAUDE.md"), "Rules.\nMore.\n").unwrap();
    let res = post(&h, path, &[("csrf", &h.csrf), ("base", &base)], true).await;
    assert_eq!(res.status, StatusCode::CONFLICT);
    assert!(
        res.body.contains("changed since you opened"),
        "{}",
        res.body
    );

    // Uncommitted changes made outside Mixtape.
    let res = confirm(&h, path, &[]).await;
    assert_eq!(res.status, StatusCode::CONFLICT);
    assert!(res.body.contains("uncommitted changes"), "{}", res.body);
    git(&h.project, &["checkout", "--", "CLAUDE.md"]);

    // Not on main.
    git(&h.project, &["checkout", "-q", "-b", "feature"]);
    let res = confirm(&h, path, &[]).await;
    assert_eq!(res.status, StatusCode::CONFLICT);
    assert!(res.body.contains("not main"), "{}", res.body);
    git(&h.project, &["checkout", "-q", "main"]);

    // Unknown names never reach a write.
    for p in [
        "/instructions/shop/README.md/to-global",
        "/instructions/shop/AGENTS.md/to-agents",
        "/instructions/global/t3/use-global",
        "/instructions/nowhere/AGENTS.md/create",
    ] {
        let res = post(&h, p, &[("csrf", &h.csrf)], true).await;
        assert_eq!(res.status, StatusCode::NOT_FOUND, "{p}");
    }
    assert_eq!(read(&h.project.join("CLAUDE.md")), "Rules.\n");
    assert!(h.project.join("AGENTS.md").exists());
    assert_eq!(commits(&h.project), 1);
    assert_eq!(commits(&h.knowledge), 1);
}

/// mxtp's copy of Global on a hub machine that also runs mxtp.
const MXTP_GLOBAL: &str = ".local/share/mixtape/sources/knowledge/AGENTS.md";

#[tokio::test]
async fn use_global_instead_drops_mxtps_import_too() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    let copy = h.home.join(MXTP_GLOBAL);
    fs::create_dir_all(copy.parent().unwrap()).unwrap();
    fs::write(&copy, GLOBAL).unwrap();
    fs::write(
        h.home.join(".claude/CLAUDE.md"),
        format!("@~/{MXTP_GLOBAL}\nPrefer rg.\n"),
    )
    .unwrap();
    let res = confirm(&h, "/instructions/global/claude-code/use-global", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.knowledge.join("AGENTS.md")),
        format!("{GLOBAL}\n<!-- mixtape: from ~/.claude/CLAUDE.md -->\n\nPrefer rg.\n"),
        "Global never gains an import of itself"
    );
}

#[tokio::test]
async fn move_to_global_drops_every_import_of_global() {
    // Imports of Global by mxtp's copy and through a link to the knowledge repo.
    let h = hub(&[("README.md", "Shop.\n")]);
    let copy = h.home.join(MXTP_GLOBAL);
    fs::create_dir_all(copy.parent().unwrap()).unwrap();
    fs::write(&copy, GLOBAL).unwrap();
    std::os::unix::fs::symlink(&h.knowledge, h.home.join("K")).unwrap();
    fs::write(
        h.project.join("AGENTS.md"),
        format!("@~/{MXTP_GLOBAL}\n@~/K/AGENTS.md\nUse pnpm.\n"),
    )
    .unwrap();
    git(&h.project, &["add", "-A"]);
    git(&h.project, &["commit", "-q", "-m", "agents"]);
    let res = confirm(&h, "/instructions/shop/AGENTS.md/to-global", &[]).await;
    assert_committed(&res);
    assert_eq!(
        read(&h.knowledge.join("AGENTS.md")),
        format!("{GLOBAL}\n<!-- mixtape: from shop/AGENTS.md -->\n\nUse pnpm.\n")
    );
}

#[tokio::test]
async fn moving_a_claude_local_md_that_imports_global_removes_it() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    fs::write(h.project.join(".git/info/exclude"), "/CLAUDE.local.md\n").unwrap();
    fs::write(
        h.project.join("CLAUDE.local.md"),
        "@~/Knowledge/AGENTS.md\nOnly mine.\n",
    )
    .unwrap();
    let res = confirm(&h, "/instructions/shop/CLAUDE.local.md/to-global", &[]).await;
    assert_committed(&res);
    assert!(!res.location.contains("kept=1"), "{}", res.location);
    assert!(!h.project.join("CLAUDE.local.md").exists());
    assert_eq!(
        read(&h.knowledge.join("AGENTS.md")),
        format!("{GLOBAL}\n<!-- mixtape: from shop/CLAUDE.local.md -->\n\nOnly mine.\n")
    );
    // The next page reads the project as it now is.
    let list = get(&h, "/instructions?scope=shop").await;
    assert!(
        !list
            .body
            .contains(r#"href="/instructions/shop/CLAUDE.local.md""#),
        "{}",
        list.body
    );
    assert!(list.body.contains("New CLAUDE.local.md"));
}

#[tokio::test]
async fn nothing_is_read_or_planned_before_the_session_is_checked() {
    let h = hub(&[("AGENTS.md", "# Shop\n"), ("CLAUDE.md", "Rules.\n")]);
    let path = "/instructions/shop/CLAUDE.md/to-agents";
    // A stale base used to answer 409, and a plan that fails 400, before the session
    // check: both mean the files were read and git ran for a stranger.
    let res = post(&h, path, &[("csrf", &h.csrf), ("base", "stale")], false).await;
    assert_eq!(res.status, StatusCode::FORBIDDEN, "{}", res.body);
    let res = post(
        &h,
        "/instructions/shop/CLAUDE.local.md/to-global",
        &[("csrf", &h.csrf)],
        false,
    )
    .await;
    assert_eq!(res.status, StatusCode::FORBIDDEN, "{}", res.body);
    // Cross-origin, with the session cookie.
    let req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, "https://elsewhere.test")
        .header(header::COOKIE, &h.cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!("csrf={}&base=stale", h.csrf)))
        .unwrap();
    assert_eq!(send(&h, req).await.status, StatusCode::FORBIDDEN);
    // Claude's option: an unknown value is refused only after the session check.
    let res = post(
        &h,
        "/instructions/claude-agents-md",
        &[("csrf", "nope"), ("value", "sometimes")],
        true,
    )
    .await;
    assert_eq!(res.status, StatusCode::FORBIDDEN, "{}", res.body);
    assert_eq!(read(&h.project.join("CLAUDE.md")), "Rules.\n");
    assert_eq!((commits(&h.project), commits(&h.knowledge)), (1, 1));
}

#[tokio::test]
async fn a_confirmation_without_a_session_goes_to_sign_in() {
    let h = hub(&[("CLAUDE.md", "Rules.\n")]);
    let req = Request::get("/instructions/shop/CLAUDE.md/to-agents")
        .header("tailscale-user-login", LOGIN)
        .body(Body::empty())
        .unwrap();
    let res = send(&h, req).await;
    assert_eq!(res.status, StatusCode::SEE_OTHER);
    assert_eq!(
        res.location,
        "/signin?next=/instructions/shop/CLAUDE.md/to-agents"
    );
}

#[tokio::test]
async fn turning_claudes_option_on_offers_to_send() {
    let h = hub(&[
        ("AGENTS.md", "# Shop\n"),
        ("CLAUDE.md", "Run the tests.\n"),
        (".gitignore", "CLAUDE.local.md\n"),
    ]);
    fs::write(h.project.join("CLAUDE.local.md"), "Mine.\n").unwrap();
    let page = get(&h, "/instructions/shop/CLAUDE.md/to-agents").await;
    assert!(page.body.contains("Also let Claude"), "{}", page.body);
    assert!(
        page.body.contains("data-send-on-save"),
        "the option commits to the knowledge repo, which can be sent: {}",
        page.body
    );
    // Without the offer the change stays in the project, so there is nothing to send.
    fs::remove_file(h.project.join("CLAUDE.local.md")).unwrap();
    let page = get(&h, "/instructions/shop/CLAUDE.md/to-agents").await;
    assert!(!page.body.contains("Also let Claude"), "{}", page.body);
    assert!(!page.body.contains("data-send-on-save"), "{}", page.body);
}

#[tokio::test]
async fn the_list_reads_this_machine_once_per_snapshot() {
    let h = hub(&[("AGENTS.md", "# Shop\n")]);
    let local = r#"href="/instructions/shop/CLAUDE.local.md""#;
    let first = get(&h, "/instructions?scope=shop").await;
    assert!(!first.body.contains(local));
    // Made outside Mixtape: the next page within the snapshot's few seconds reuses the
    // facts read with it rather than reading every file and running git again.
    fs::write(h.project.join("CLAUDE.local.md"), "Mine.\n").unwrap();
    let again = get(&h, "/instructions?scope=shop").await;
    assert!(!again.body.contains(local), "{}", again.body);
    // A save drops the snapshot and its facts together.
    let res = post(
        &h,
        "/instructions/claude-agents-md",
        &[("csrf", &h.csrf), ("value", "never")],
        true,
    )
    .await;
    assert_committed(&res);
    let after = get(&h, "/instructions?scope=shop").await;
    assert!(after.body.contains(local), "{}", after.body);
}

#[tokio::test]
async fn size_readouts_and_large_file_warning_on_list_and_detail() {
    let big_claude = "# Big Rules\n".to_owned() + &"Rule line for testing size.\n".repeat(950);
    assert!(big_claude.len() > 24 * 1024);
    let h = hub(&[
        ("AGENTS.md", "# Shop\nShort.\n"),
        ("CLAUDE.md", &big_claude),
    ]);

    let list_all = get(&h, "/instructions?scope=all").await;
    assert_eq!(list_all.status, StatusCode::OK);
    assert!(
        list_all.body.contains("15 B") || list_all.body.contains("20 B"),
        "small global/shop files show byte size: {}",
        list_all.body
    );
    assert!(
        list_all.body.contains(r#"class="instr-size mono warn""#),
        "large file gets subtle warn emphasis: {}",
        list_all.body
    );
    assert!(
        list_all.body.contains("Approaching Codex's 32 KB limit"),
        "tooltip warns about Codex 32 KB cap: {}",
        list_all.body
    );

    let detail = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert_eq!(detail.status, StatusCode::OK);
    assert!(detail.body.contains("<dt>Size</dt>"), "{}", detail.body);
    assert!(detail.body.contains("instr-size-warn"), "{}", detail.body);
    assert!(detail.body.contains("lines"), "{}", detail.body);
}

#[tokio::test]
async fn global_agent_toggle_switches_suppress_warning_and_commit_placements() {
    let h = hub_with(&[("AGENTS.md", "# Shop\n")], true);
    let before = get(&h, "/instructions").await;
    assert!(before.body.contains("Not read by Codex"), "{}", before.body);

    // Toggle Codex OFF for Global AGENTS.md.
    let res = post(
        &h,
        "/instructions/global/AGENTS.md/agents",
        &[
            ("csrf", &h.csrf),
            ("agent", "codex"),
            ("mode", "off"),
            ("back", "/instructions/global/AGENTS.md"),
        ],
        true,
    )
    .await;
    assert_committed(&res);
    assert!(
        read(&h.knowledge.join("mixtape/placements.toml")).contains("global-off = [\"codex\"]"),
        "{}",
        read(&h.knowledge.join("mixtape/placements.toml"))
    );

    let after_list = get(&h, "/instructions").await;
    assert!(
        !after_list.body.contains("Not read by Codex"),
        "opted-out agent warning suppressed: {}",
        after_list.body
    );

    let detail = get(&h, "/instructions/global/AGENTS.md").await;
    assert!(
        detail.body.contains("off (opted out of Global)"),
        "{}",
        detail.body
    );

    // Cursor has no global instructions file -> refused cleanly.
    let cursor_res = post(
        &h,
        "/instructions/global/AGENTS.md/agents",
        &[("csrf", &h.csrf), ("agent", "cursor"), ("mode", "off")],
        true,
    )
    .await;
    assert_eq!(cursor_res.status, StatusCode::CONFLICT);

    // Toggle Codex back ON clears global-off.
    let res_on = post(
        &h,
        "/instructions/global/AGENTS.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "on")],
        true,
    )
    .await;
    assert_committed(&res_on);
    assert!(
        !read(&h.knowledge.join("mixtape/placements.toml")).contains("global-off"),
        "{}",
        read(&h.knowledge.join("mixtape/placements.toml"))
    );
    let detail_again = get(&h, "/instructions/global/AGENTS.md").await;
    assert!(
        detail_again
            .body
            .contains("uses its own ~/.codex/AGENTS.md"),
        "{}",
        detail_again.body
    );
}

#[tokio::test]
async fn project_agent_switches_bridge_silence_and_filter_bridge_files() {
    let h = hub_with(&[("CLAUDE.md", "# Shop\nOnly Claude file.\n")], true);
    // Also mark Antigravity as installed on the hub machine.
    fs::create_dir_all(h.home.join(".gemini/config")).unwrap();

    let list_before = get(&h, "/instructions?scope=shop").await;
    assert!(
        list_before
            .body
            .contains("Not read by Codex and Antigravity"),
        "{}",
        list_before.body
    );

    // Toggle Codex ON -> creates local git-excluded AGENTS.md -> CLAUDE.md bridge!
    let res = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[
            ("csrf", &h.csrf),
            ("agent", "codex"),
            ("mode", "on"),
            ("back", "/instructions/shop/CLAUDE.md"),
        ],
        true,
    )
    .await;
    assert_committed(&res);
    assert!(
        read(&h.knowledge.join("mixtape/placements.toml")).contains("bridge = [\"codex\"]"),
        "{}",
        read(&h.knowledge.join("mixtape/placements.toml"))
    );
    assert_eq!(
        fs::read_link(h.project.join("AGENTS.md")).unwrap(),
        PathBuf::from("CLAUDE.md")
    );
    assert_eq!(
        git(&h.project, &["status", "--porcelain"]),
        "",
        "local bridge must stay excluded from git status"
    );

    // Bridged AGENTS.md is filtered from /instructions?scope=shop (no duplicate row!),
    // AND "Not read by" clears because both Codex and Antigravity read AGENTS.md!
    let list_bridged = get(&h, "/instructions?scope=shop").await;
    assert!(
        !list_bridged
            .body
            .contains(r#"href="/instructions/shop/AGENTS.md""#),
        "Mixtape-created AGENTS.md bridge must not show as a duplicate row: {}",
        list_bridged.body
    );
    assert!(
        !list_bridged.body.contains("Not read by Codex"),
        "warning cleared once bridged: {}",
        list_bridged.body
    );
    let detail_bridged = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert!(
        detail_bridged
            .body
            .contains("reads via Mixtape's local git-excluded AGENTS.md bridge"),
        "shared bridge state shown for Codex & Antigravity: {}",
        detail_bridged.body
    );

    // Toggle Codex OFF -> removes AGENTS.md symlink and silences Codex in rule.off!
    let res_off = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "off")],
        true,
    )
    .await;
    assert_committed(&res_off);
    assert!(fs::symlink_metadata(h.project.join("AGENTS.md")).is_err());
    let list_off = get(&h, "/instructions?scope=shop").await;
    assert!(
        list_off.body.contains("Not read by Antigravity"),
        "Codex suppressed, only Antigravity unread: {}",
        list_off.body
    );
    assert!(!list_off.body.contains("Not read by Codex"));

    // Ignore Antigravity -> clears all unread warnings!
    let res_ignore = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "antigravity"), ("mode", "off")],
        true,
    )
    .await;
    assert_committed(&res_ignore);
    let list_clear = get(&h, "/instructions?scope=shop").await;
    assert!(
        !list_clear.body.contains("Not read by"),
        "all warnings cleared: {}",
        list_clear.body
    );
}

#[tokio::test]
async fn project_views_surface_claude_reads_agents_md_and_return_to_project() {
    let h = hub(&[("AGENTS.md", "# Shop\n"), ("CLAUDE.md", "# Shop Claude\n")]);
    let list = get(&h, "/instructions?scope=shop").await;
    assert!(
        list.body
            .contains("Claude Code reads a project's AGENTS.md"),
        "project list surfaces Claude AGENTS.md setting: {}",
        list.body
    );

    let detail = get(&h, "/instructions/shop/AGENTS.md").await;
    assert!(
        detail.body.contains("Have Claude read AGENTS.md"),
        "project detail aside offers 1-click Have Claude read AGENTS.md: {}",
        detail.body
    );
    assert!(
        detail
            .body
            .contains("Global Claude Code setting (applies to all projects on Claude Code"),
        "{}",
        detail.body
    );

    let res = post(
        &h,
        "/instructions/claude-agents-md",
        &[
            ("csrf", &h.csrf),
            ("value", "alongside"),
            ("next", "/instructions/shop/AGENTS.md"),
        ],
        true,
    )
    .await;
    assert_committed(&res);
    assert!(
        res.location.starts_with("/instructions/shop/AGENTS.md?"),
        "redirects back to current project page: {}",
        res.location
    );

    let after = get(&h, "/instructions/shop/AGENTS.md").await;
    assert!(
        !after.body.contains("Have Claude read AGENTS.md"),
        "1-click button hides once already alongside"
    );
}

#[tokio::test]
async fn instruction_agents_enforces_auth_and_cli_admin_api() {
    let h = hub(&[("CLAUDE.md", "# Shop\n")]);

    // Unauthenticated & bad CSRF refused with 403.
    let unauth = post(
        &h,
        "/instructions/global/AGENTS.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "off")],
        false,
    )
    .await;
    assert_eq!(unauth.status, StatusCode::FORBIDDEN);
    let bad_csrf = post(
        &h,
        "/instructions/global/AGENTS.md/agents",
        &[("csrf", "wrong"), ("agent", "codex"), ("mode", "off")],
        true,
    )
    .await;
    assert_eq!(bad_csrf.status, StatusCode::FORBIDDEN);

    // Admin CLI API requires a bearer token.
    let no_token = Request::post("/api/admin/instructions/shop/CLAUDE.md/agents")
        .header("tailscale-user-login", LOGIN)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(r#"{"on":["codex"]}"#))
        .unwrap();
    assert_eq!(send(&h, no_token).await.status, StatusCode::UNAUTHORIZED);

    // Bad agent/mode with Accept: application/json returns structured JSON {error}.
    let bad_json = Request::post("/instructions/shop/CLAUDE.md/agents")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, "https://hub.test")
        .header(header::COOKIE, &h.cookie)
        .header(header::ACCEPT, "application/json")
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!("csrf={}&agent=nope&mode=on", h.csrf)))
        .unwrap();
    let res = send(&h, bad_json).await;
    assert_eq!(res.status, StatusCode::BAD_REQUEST, "{}", res.body);
    let parsed: serde_json::Value = serde_json::from_str(&res.body).unwrap();
    assert_eq!(parsed["error"], "Unknown agent.");
}

#[tokio::test]
async fn real_user_symlinks_are_not_classified_as_mixtape_bridges() {
    let h = hub(&[("CLAUDE.md", "# Shop\n")]);
    std::os::unix::fs::symlink("CLAUDE.md", h.project.join("AGENTS.md")).unwrap();
    git(&h.project, &["add", "AGENTS.md"]);
    git(&h.project, &["commit", "-q", "-m", "commit symlink"]);

    let list = get(&h, "/instructions?scope=shop").await;
    assert!(
        list.body.contains(r#"href="/instructions/shop/AGENTS.md""#),
        "real git-tracked symlink AGENTS.md -> CLAUDE.md stays listed: {}",
        list.body
    );
    let detail = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert!(
        detail
            .body
            .contains("through the repository's own AGENTS.md link"),
        "real symlink uses native_locked_reason Link branch: {}",
        detail.body
    );
    assert!(
        !detail
            .body
            .contains("reads via Mixtape's local git-excluded AGENTS.md bridge"),
        "real symlink must not be labeled as Mixtape bridge: {}",
        detail.body
    );
}

#[tokio::test]
async fn occupied_bridge_target_is_locked_refused_and_stale_bridge_warns() {
    let h = hub_with(
        &[
            ("CLAUDE.md", "# Shop Claude\n"),
            ("AGENTS.md", "# Shop Agents\n"),
        ],
        true,
    );

    // Turning Codex ON for CLAUDE.md must be refused because real AGENTS.md already exists.
    let refused = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "on")],
        true,
    )
    .await;
    assert_eq!(refused.status, StatusCode::CONFLICT, "{}", refused.body);
    assert!(
        refused
            .body
            .contains("AGENTS.md already exists in this repository"),
        "{}",
        refused.body
    );

    // Turning Claude OFF for CLAUDE.md (native direct reader) must be refused.
    let refused_off = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "claude-code"), ("mode", "off")],
        true,
    )
    .await;
    assert_eq!(
        refused_off.status,
        StatusCode::CONFLICT,
        "{}",
        refused_off.body
    );

    // UI locks Codex's switch with (i) explanation and keeps Ignore button.
    let detail = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert!(
        detail
            .body
            .contains("AGENTS.md already exists in this repository, so Mixtape won't overwrite it with a local bridge."),
        "{}",
        detail.body
    );
    assert!(
        detail.body.contains("Ignore Codex for CLAUDE.md"),
        "Ignore stays available on occupied target: {}",
        detail.body
    );

    // Stale bridge rule in placements.toml for occupied target shows warn state and is NOT counted as reading!
    fs::create_dir_all(h.knowledge.join("mixtape")).unwrap();
    fs::write(
        h.knowledge.join("mixtape/placements.toml"),
        "[instructions.project.shop.\"CLAUDE.md\"]\nbridge = [\"codex\"]\n",
    )
    .unwrap();
    git(&h.knowledge, &["add", "-A"]);
    git(&h.knowledge, &["commit", "-q", "-m", "stale bridge rule"]);
    // Invalidate snapshot by posting a no-op/setting or just use a fresh hub request after cache or post claude option.
    let _ = post(
        &h,
        "/instructions/claude-agents-md",
        &[("csrf", &h.csrf), ("value", "when-no-claude-md")],
        true,
    )
    .await;

    let list_stale = get(&h, "/instructions?scope=shop").await;
    assert!(
        list_stale.body.contains("Not read by Codex"),
        "stale bridge on occupied target must not count Codex as reading: {}",
        list_stale.body
    );
    let detail_stale = get(&h, "/instructions/shop/CLAUDE.md").await;
    assert!(
        detail_stale
            .body
            .contains("AGENTS.md already exists here; local bridge skipped"),
        "{}",
        detail_stale.body
    );
}

#[tokio::test]
async fn shared_bridge_keeps_silenced_agent_in_row_readers() {
    let h = hub_with(&[("CLAUDE.md", "# Shop\n")], true);
    fs::create_dir_all(h.home.join(".gemini/config")).unwrap();

    // First ignore Antigravity, then turn on Codex's AGENTS.md bridge (which Antigravity also reads).
    let res_off = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "antigravity"), ("mode", "off")],
        true,
    )
    .await;
    assert_committed(&res_off);
    let res_on = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "on")],
        true,
    )
    .await;
    assert_committed(&res_on);

    // Row marks must show every agent reads it (including Antigravity via the shared bridge!).
    let list = get(&h, "/instructions?scope=shop").await;
    assert!(
        list.body.contains(r#"aria-label="Every agent has it""#),
        "shared-bridge reader must stay in row readers even if rule.off had it: {}",
        list.body
    );
}

#[tokio::test]
async fn make_it_agents_md_cleanly_replaces_active_mixtape_bridge_and_prunes_rule() {
    let h = hub_with(&[("CLAUDE.md", "# Shop\nShip cleanly.\n")], true);
    let res_bridge = post(
        &h,
        "/instructions/shop/CLAUDE.md/agents",
        &[("csrf", &h.csrf), ("agent", "codex"), ("mode", "on")],
        true,
    )
    .await;
    assert_committed(&res_bridge);
    assert_eq!(
        fs::read_link(h.project.join("AGENTS.md")).unwrap(),
        PathBuf::from("CLAUDE.md")
    );

    // Now click "Make it AGENTS.md" -> unlinks Mixtape bridge, commits real AGENTS.md, deletes CLAUDE.md, prunes rule!
    let page = get(&h, "/instructions/shop/CLAUDE.md/to-agents").await;
    assert_eq!(page.status, StatusCode::OK, "{}", page.body);
    assert!(page.body.contains("Make it AGENTS.md"), "{}", page.body);
    let res = confirm(&h, "/instructions/shop/CLAUDE.md/to-agents", &[]).await;
    assert_committed(&res);

    let meta = fs::symlink_metadata(h.project.join("AGENTS.md")).unwrap();
    assert!(!meta.file_type().is_symlink() && meta.is_file());
    assert_eq!(
        read(&h.project.join("AGENTS.md")),
        "# Shop\nShip cleanly.\n"
    );
    assert!(!h.project.join("CLAUDE.md").exists());
    assert_eq!(git(&h.project, &["status", "--porcelain"]), "");
    let exclude = fs::read_to_string(h.project.join(".git/info/exclude")).unwrap_or_default();
    assert!(!exclude.contains("instruction-bridges"), "{exclude}");
    let placements =
        fs::read_to_string(h.knowledge.join("mixtape/placements.toml")).unwrap_or_default();
    assert!(!placements.contains("CLAUDE.md"), "{placements}");
}
