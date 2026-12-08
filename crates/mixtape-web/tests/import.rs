//! Bringing things into Mixtape over HTTP, against a temporary home, a temporary git store
//! and a signed-in test hub: skills (links inside skipped, clashes), Claude Code's notes,
//! hooks, Leave it outside, Tidy up, and the refusals.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::{HarnessKind, Slug};
use mixtape_fs::{Project, Sources};
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

mod serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const COOKIE: &str = "__Host-mixtape";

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

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"])
        .trim()
        .parse()
        .unwrap()
}

fn last_message(dir: &Path) -> String {
    git(dir, &["log", "-1", "--format=%s"]).trim().to_owned()
}

struct Hub {
    _tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
    shop: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

/// A home with Claude Code and Codex set up, a knowledge repo and one project.
fn hub() -> Hub {
    hub_with(false)
}

/// Like [`hub`]; with `public`, also a public skills repo holding its own `same`.
fn hub_with(public: bool) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            ("skills/same/SKILL.md", "---\ndescription: s\n---\nSame\n"),
            (
                "skills/diff/SKILL.md",
                "---\ndescription: d\n---\nMixtape's\n",
            ),
            ("memory/projects/shop/same.md", "Same.\n"),
            ("memory/projects/shop/differs.md", "Mixtape's.\n"),
        ],
    );
    let shop = home.join("Projects/shop");
    repo(
        &shop,
        &[
            ("AGENTS.md", "# Shop\n"),
            (
                ".claude/skills/claude-only/SKILL.md",
                "---\ndescription: c\n---\nC\n",
            ),
        ],
    );
    fs::create_dir_all(home.join(".codex")).unwrap();
    let claude = home.join(".claude/skills");
    write(
        &claude.join("own/SKILL.md"),
        "---\ndescription: mine\n---\nMine\n",
    );
    write(&claude.join("own/scripts/run.sh"), "#!/bin/sh\necho hi\n");
    fs::set_permissions(
        claude.join("own/scripts/run.sh"),
        fs::Permissions::from_mode(0o755),
    )
    .unwrap();
    symlink("/etc/hostname", claude.join("own/leak")).unwrap();
    write(
        &claude.join("same/SKILL.md"),
        "---\ndescription: s\n---\nSame\n",
    );
    write(
        &claude.join("diff/SKILL.md"),
        "---\ndescription: d\n---\nTheirs\n",
    );
    write(
        &home.join(".claude/settings.json"),
        r#"{"model":"x","hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[
          {"type":"command","command":"python3 ~/.claude/hooks/no-worktrees.py","timeout":10},
          {"type":"command","command":"API_KEY=abc123 notify.sh"}]}]}}"#,
    );
    write(
        &home.join(".claude/hooks/no-worktrees.py"),
        "import sys\nsys.exit(0)\n",
    );
    let notes = mixtape_harness_memory(&home, &shop);
    write(
        &notes.join("new.md"),
        "---\nname: new\n---\nNew, kept byte for byte.\n",
    );
    write(&notes.join("same.md"), "Same.\n");
    write(&notes.join("differs.md"), "This machine's.\n");

    let public_skills = public.then(|| {
        let dir = home.join("Skills");
        repo(
            &dir,
            &[("same/SKILL.md", "---\ndescription: p\n---\nPublic\n")],
        );
        dir
    });
    let sources = Sources {
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills,
        projects: vec![Project {
            name: Slug::new("shop").unwrap(),
            root: shop.clone(),
        }],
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
        shop,
        cookie,
        csrf,
    }
}

/// Claude Code's memory folder for a repo (as `mixtape_harness::claude_project_memory`).
fn mixtape_harness_memory(home: &Path, repo: &Path) -> PathBuf {
    let key: String = repo
        .to_string_lossy()
        .chars()
        .map(|c| if c.is_ascii_alphanumeric() { c } else { '-' })
        .collect();
    home.join(".claude/projects").join(key).join("memory")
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

async fn get(hub: &Hub, path: &str) -> String {
    let req = Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .body(Body::empty())
        .unwrap();
    let (status, _, body) = send(hub, req).await;
    assert_eq!(status, StatusCode::OK, "{path}: {body}");
    // Askama writes ' as &#39;.
    body.replace("&#39;", "'")
}

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> (StatusCode, String, String) {
    post_as(hub, path, fields, true).await
}

async fn post_as(
    hub: &Hub,
    path: &str,
    fields: &[(&str, &str)],
    signed_in: bool,
) -> (StatusCode, String, String) {
    let mut all = vec![("csrf", hub.csrf.as_str())];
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
    send(hub, req.body(Body::from(body)).unwrap()).await
}

/// The value of the first `name="key"` field after `marker` on a page.
fn key_after(page: &str, marker: &str) -> String {
    let from = page
        .find(marker)
        .unwrap_or_else(|| panic!("{marker} not on the page"));
    let rest = &page[from..];
    let at = rest.find(r#"name="key" value=""#).unwrap() + r#"name="key" value=""#.len();
    let end = rest[at..].find('"').unwrap();
    rest[at..at + end].to_owned()
}

#[tokio::test]
async fn a_skill_is_copied_and_committed_without_the_links_inside() {
    let hub = hub();
    let page = get(&hub, "/skills").await;
    assert!(
        page.contains("Outside Mixtape") && page.contains("Its own folder in ~/.claude/skills")
    );
    assert!(
        page.contains("A copy leaves out leak"),
        "left-out entries are named"
    );
    let before = commits(&hub.knowledge);
    let (status, location, body) = post(
        &hub,
        "/import/skill",
        &[("key", "skill:~/.claude/skills/own")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/skills?done=skipped-1&saved="),
        "{location}"
    );
    let k = &hub.knowledge;
    assert_eq!(commits(k), before + 1);
    assert_eq!(
        last_message(k),
        "Bring own into Mixtape from ~/.claude/skills/own"
    );
    assert_eq!(
        fs::read_to_string(k.join("skills/own/SKILL.md")).unwrap(),
        "---\ndescription: mine\n---\nMine\n"
    );
    assert!(fs::symlink_metadata(k.join("skills/own/leak")).is_err());
    let mode = fs::metadata(k.join("skills/own/scripts/run.sh"))
        .unwrap()
        .permissions()
        .mode();
    assert!(mode & 0o111 != 0, "execute bit kept");
    assert_eq!(git(k, &["status", "--porcelain"]), "");
    // The original stays until mixtaped replaces it; the page now calls it Mixtape's.
    assert!(hub.home.join(".claude/skills/own/SKILL.md").exists());
    let page = get(&hub, &location).await;
    assert!(page.contains("wasn't copied"), "{page}");
}

#[tokio::test]
async fn home_skills_and_tidy_count_outside_mixtape_the_same_way() {
    let hub = hub();
    // A tool's skill, linked into Claude's folder: listed, never offered.
    write(
        &hub.home.join(".local/share/toolbox/skills/tool/SKILL.md"),
        "---\ndescription: t\n---\nT\n",
    );
    symlink(
        hub.home.join(".local/share/toolbox/skills/tool"),
        hub.home.join(".claude/skills/tool"),
    )
    .unwrap();
    // own can come in and diff can be compared; same is already in Mixtape; the shop's
    // .claude/skills folder is the one project item.
    let offer = "2 outside skills, 1 project skill";
    let home = get(&hub, "/").await;
    assert!(home.contains(offer), "{home}");
    let skills = get(&hub, "/skills").await;
    assert!(skills.contains(offer), "{skills}");
    let head = r#"<h2>Outside Mixtape</h2><span class="count">2</span>"#;
    assert!(skills.contains(head), "{skills}");
    let outside =
        &skills[skills.find(r#"id="outside""#).unwrap()..skills.find(r#"id="built-in""#).unwrap()];
    assert!(
        outside.contains(">own<") && outside.contains(">diff<"),
        "{outside}"
    );
    assert!(
        !outside.contains(">same<") && !outside.contains(">tool<"),
        "{outside}"
    );
    let folded = &skills[skills.find(r#"id="built-in""#).unwrap()..];
    assert!(
        folded.contains(">same<") && folded.contains(">tool<"),
        "{folded}"
    );
    let tidy = get(&hub, "/skills/tidy").await;
    assert!(tidy.contains(head), "{tidy}");
}

#[tokio::test]
async fn a_clash_with_an_identical_skill_copies_nothing() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let (status, location, _) = post(
        &hub,
        "/import/skill",
        &[("key", "skill:~/.claude/skills/same")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(
        location.contains("done=already") && location.contains("unchanged=1"),
        "{location}"
    );
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn a_different_clash_is_compared_and_theirs_can_replace_mixtape_s() {
    let hub = hub();
    let key = "skill:~/.claude/skills/diff";
    let before = commits(&hub.knowledge);
    let (status, location, _) = post(&hub, "/import/skill", &[("key", key)]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert!(location.starts_with("/import/compare?key="), "{location}");
    assert_eq!(
        commits(&hub.knowledge),
        before,
        "nothing changes before a choice"
    );
    let page = get(&hub, &location).await;
    assert!(page.contains("Mixtape's copy"));
    assert!(
        page.contains("Theirs") && page.contains("Differs"),
        "{page}"
    );
    assert!(page.contains("Keep Mixtape"));
    let (status, _, body) = post(&hub, "/import/skill/theirs", &[("key", key)]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("skills/diff/SKILL.md")).unwrap(),
        "---\ndescription: d\n---\nTheirs\n"
    );
    assert_eq!(commits(&hub.knowledge), before + 1);
}

#[tokio::test]
async fn claude_s_notes_come_in_byte_for_byte_and_identical_ones_are_skipped() {
    let hub = hub();
    let page = get(&hub, "/memory?scope=shop").await;
    assert!(page.contains("new.md") && page.contains("Mixtape's copy differs"));
    let before = commits(&hub.knowledge);
    let (status, location, body) = post(&hub, "/import/notes", &[("scope", "shop")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/memory?scope=shop&done=notes"),
        "{location}"
    );
    let k = &hub.knowledge;
    assert_eq!(commits(k), before + 1);
    let store = k.join("memory/projects/shop");
    assert_eq!(
        fs::read(store.join("new.md")).unwrap(),
        fs::read(mixtape_harness_memory(&hub.home, &hub.shop).join("new.md")).unwrap()
    );
    let index = fs::read_to_string(store.join("index.md")).unwrap();
    assert!(
        index.contains("- [new.md](new.md) · from test-hub"),
        "{index}"
    );
    assert!(!index.contains("same.md") && !index.contains("differs.md"));
    assert_eq!(
        fs::read_to_string(store.join("differs.md")).unwrap(),
        "Mixtape's.\n"
    );
    let changed = git(k, &["show", "--name-only", "--format=", "HEAD"]);
    let mut changed: Vec<&str> = changed.lines().collect();
    changed.sort_unstable();
    assert_eq!(
        changed,
        [
            "memory/projects/shop/index.md",
            "memory/projects/shop/new.md"
        ]
    );

    // Nothing new is left, so a second Bring all in commits nothing.
    let (_, location, _) = post(&hub, "/import/notes", &[("scope", "shop")]).await;
    assert!(location.contains("unchanged=1"), "{location}");

    // A note Mixtape has with other text needs the owner's word.
    let page = get(&hub, "/memory?scope=shop").await;
    let key = key_after(&page, "differs.md");
    let (status, _, body) = post(&hub, "/import/note", &[("key", &key)]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    let (status, _, _) = post(&hub, "/import/note", &[("key", &key), ("replace", "1")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        fs::read_to_string(store.join("differs.md")).unwrap(),
        "This machine's.\n"
    );
}

#[tokio::test]
async fn a_hook_becomes_a_valid_hook_toml_and_script() {
    let hub = hub();
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("API_KEY=••••") && !page.contains("abc123"),
        "masked"
    );
    let key = key_after(&page, "no-worktrees.py");
    let (status, location, body) = post(
        &hub,
        "/import/hook",
        &[("key", &key), ("name", "no-worktrees")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=hook"), "{location}");
    let k = &hub.knowledge;
    let script = k.join("hooks/no-worktrees/run.sh");
    let text = fs::read_to_string(&script).unwrap();
    // The script it ran comes along, and run.sh calls the copy beside it.
    assert!(
        text.starts_with("#!/bin/sh\n")
            && text.ends_with("python3 \"$(dirname \"$0\")/no-worktrees.py\"\n"),
        "{text}"
    );
    assert!(fs::metadata(&script).unwrap().permissions().mode() & 0o111 != 0);
    assert_eq!(
        fs::read_to_string(k.join("hooks/no-worktrees/no-worktrees.py")).unwrap(),
        "import sys\nsys.exit(0)\n"
    );
    let sources = Sources {
        home: hub.home.clone(),
        knowledge: k.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let catalog = mixtape_fs::load_catalog(&sources);
    let hook = catalog
        .hooks
        .iter()
        .find(|h| h.name.as_str() == "no-worktrees")
        .unwrap_or_else(|| panic!("{:?}", catalog.problems));
    assert!(hook.script_present);
    assert_eq!(hook.manifest.event, HookEvent::PreToolUse);
    assert_eq!(hook.manifest.matcher.as_deref(), Some("Bash"));
    assert_eq!(hook.manifest.timeout, Some(10));
    assert_eq!(hook.manifest.harnesses, Some(vec![HarnessKind::ClaudeCode]));
    assert_eq!(
        hook.manifest.replaces.as_deref(),
        Some("python3 ~/.claude/hooks/no-worktrees.py")
    );
    assert!(catalog.problems.is_empty(), "{:?}", catalog.problems);

    // Once brought in, the hand-made entry is no longer offered outside Mixtape, so a
    // second Bring all in commits nothing instead of creating a "-2" duplicate.
    // (In Mixtape's own drawer now previews the carried run.sh script.)
    let page = get(&hub, "/hooks").await;
    let outside = page.split_once(r#"id="outside""#).map_or("", |(_, s)| s);
    assert!(
        !outside.contains("no-worktrees.py"),
        "already-imported hook should leave Outside Mixtape"
    );
    assert!(
        page.contains("hook-script-body"),
        "brought-in hook shows its inline script preview"
    );
    let before = commits(&hub.knowledge);
    let (_, location, _) = post(&hub, "/import/hooks", &[]).await;
    assert!(location.contains("unchanged=1"), "{location}");
    assert_eq!(commits(&hub.knowledge), before);

    // Deleting a hook from Mixtape removes its folder in one commit.
    let (status, location, body) = post(&hub, "/hooks/global/no-worktrees/delete", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/hooks?done=hook-deleted"),
        "{location}"
    );
    assert!(!k.join("hooks/no-worktrees").exists());
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("no-worktrees.py"),
        "the still-present hand-made entry reappears once deleted from Mixtape"
    );

    // A command holding a secret never goes in git.
    let key = key_after(&page, "notify.sh");
    let (status, _, body) = post(&hub, "/import/hook", &[("key", &key)]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("secret"));
}

#[tokio::test]
async fn left_outside_is_recorded_and_not_offered_again() {
    let hub = hub();
    let key = "skill:~/.claude/skills/own";
    let (status, location, body) = post(&hub, "/import/keep", &[("key", key)]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/skills?done=kept"), "{location}");
    let placements = fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
    assert!(
        placements.contains("skill:~/.claude/skills/own"),
        "{placements}"
    );
    assert!(
        !placements.contains(hub.home.to_str().unwrap()),
        "no absolute home in git"
    );
    let page = get(&hub, "/skills").await;
    assert!(!page.contains(r#"value="skill:~/.claude/skills/own""#));
    assert!(page.contains("1 more you chose to leave outside"));
}

#[tokio::test]
async fn changes_are_refused_when_the_store_is_dirty_or_the_item_is_unknown() {
    let hub = hub();
    write(
        &hub.knowledge.join("mixtape/placements.toml"),
        "# by hand\n",
    );
    let before = commits(&hub.knowledge);
    let (status, _, body) = post(
        &hub,
        "/import/keep",
        &[("key", "skill:~/.claude/skills/own")],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("uncommitted"), "{body}");
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap(),
        "# by hand\n"
    );
    let (status, _, _) = post(&hub, "/import/skill", &[("key", "skill:~/.ssh")]).await;
    assert_eq!(status, StatusCode::CONFLICT);
    let (status, _, _) = post_as(
        &hub,
        "/import/skill",
        &[("key", "skill:~/.claude/skills/own")],
        false,
    )
    .await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    assert_eq!(commits(&hub.knowledge), before);
    assert!(!hub.knowledge.join("skills/own").exists());
}

#[tokio::test]
async fn tidy_up_commits_once_per_repo() {
    let hub = hub();
    let page = get(&hub, "/skills/tidy").await;
    assert!(
        page.contains("Move claude-only to .agents/skills"),
        "{page}"
    );
    let k_before = commits(&hub.knowledge);
    let s_before = commits(&hub.shop);
    let (status, location, body) = post(
        &hub,
        "/skills/tidy",
        &[
            ("r0", "bring:skill:~/.claude/skills/own"),
            ("share", "shop/claude-only"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/skills/tidy?saved="), "{location}");
    assert_eq!(commits(&hub.knowledge), k_before + 1);
    assert_eq!(commits(&hub.shop), s_before + 1);
    assert!(hub.knowledge.join("skills/own/SKILL.md").exists());
    assert!(
        hub.shop
            .join(".agents/skills/claude-only/SKILL.md")
            .exists()
    );
    assert!(!hub.shop.join(".claude/skills/claude-only").exists());
    assert_eq!(
        last_message(&hub.shop),
        "Tidy up shop: move 1 skill to .agents/skills"
    );
    // A stale choice changes nothing.
    let (status, _, _) = post(&hub, "/skills/tidy", &[("share", "shop/claude-only")]).await;
    assert_eq!(status, StatusCode::CONFLICT);
}

#[tokio::test]
async fn tidy_up_can_keep_project_copy_and_remove_global() {
    let hub = hub();
    // Create a project copy of a skill that already exists in Global (`same`).
    write(
        &hub.shop.join(".agents/skills/same/SKILL.md"),
        "---\ndescription: project copy\n---\nProject body\n",
    );
    git(&hub.shop, &["add", "-A"]);
    git(&hub.shop, &["commit", "-q", "-m", "add shop copy"]);

    let page = get(&hub, "/skills/tidy").await;
    assert!(page.contains("In both Global and shop"), "{page}");
    assert!(page.contains("Keep in shop"), "{page}");
    assert!(page.contains("Keep in Global"), "{page}");
    assert!(page.contains("Keep both"), "{page}");

    let k_before = commits(&hub.knowledge);
    let s_before = commits(&hub.shop);
    let (status, location, body) =
        post(&hub, "/skills/tidy", &[("d0", "keep-project:shop/same")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/skills/tidy?saved="), "{location}");
    assert_eq!(commits(&hub.knowledge), k_before + 1);
    assert_eq!(commits(&hub.shop), s_before, "project repo untouched");
    assert!(!hub.knowledge.join("skills/same").exists());
    assert!(hub.shop.join(".agents/skills/same/SKILL.md").exists());
}

/// The page offers one choice per copy (keep here, keep in Global, keep both); a form
/// that asks to drop both copies of one skill, as no page sends, must change nothing.
#[tokio::test]
async fn tidy_up_never_drops_both_copies_of_a_skill() {
    let hub = hub();
    write(
        &hub.shop.join(".agents/skills/same/SKILL.md"),
        "---\ndescription: project copy\n---\nProject body\n",
    );
    git(&hub.shop, &["add", "-A"]);
    git(&hub.shop, &["commit", "-q", "-m", "add shop copy"]);
    let k_before = commits(&hub.knowledge);
    let s_before = commits(&hub.shop);
    for fields in [
        &[("drop", "shop/same"), ("drop_global", "shop/same")][..],
        &[
            ("d0", "keep-project:shop/same"),
            ("d1", "keep-global:shop/same"),
        ][..],
    ] {
        let (status, _, body) = post(&hub, "/skills/tidy", fields).await;
        assert_eq!(status, StatusCode::CONFLICT, "{fields:?}: {body}");
        assert!(body.contains("Keep one copy of same"), "{body}");
    }
    assert_eq!(commits(&hub.knowledge), k_before);
    assert_eq!(commits(&hub.shop), s_before);
    assert!(hub.knowledge.join("skills/same/SKILL.md").exists());
    assert!(hub.shop.join(".agents/skills/same/SKILL.md").exists());
}

/// Deleting a hook: only with a session, the CSRF token and this origin; only a hook
/// folder of Mixtape's (never a crafted name, a link, or something git doesn't track); and
/// a project's hook commits in that project.
#[tokio::test]
async fn a_hook_is_deleted_only_safely() {
    let hub = hub();
    let toml = "description = \"Guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n";
    let k = &hub.knowledge;
    write(&k.join("hooks/guard/hook.toml"), toml);
    write(&k.join("hooks/guard/run.sh"), "#!/bin/sh\n");
    write(&k.join("hooks/private/hook.toml"), toml);
    write(&k.join(".gitignore"), "hooks/private/\n");
    let elsewhere = hub.home.join("elsewhere");
    write(&elsewhere.join("hook.toml"), toml);
    symlink(&elsewhere, k.join("hooks/linked")).unwrap();
    git(k, &["add", "-A"]);
    git(k, &["commit", "-q", "-m", "hooks"]);
    write(&hub.shop.join(".agents/hooks/lint/hook.toml"), toml);
    git(&hub.shop, &["add", "-A"]);
    git(&hub.shop, &["commit", "-q", "-m", "hook"]);
    let k_before = commits(k);
    let s_before = commits(&hub.shop);

    // No session, no token, another site.
    let (status, _, _) = post_as(&hub, "/hooks/global/guard/delete", &[], false).await;
    assert_eq!(status, StatusCode::FORBIDDEN);
    let req = Request::post("/hooks/global/guard/delete")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, "https://evil.test")
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!("csrf={}", hub.csrf)))
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::FORBIDDEN);
    let req = Request::post("/hooks/global/guard/delete")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from("csrf=wrong"))
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::FORBIDDEN);

    // Crafted names and scopes, a linked folder, a folder git ignores.
    for path in [
        "/hooks/global/..%2Fskills%2Fsame/delete",
        "/hooks/global/../delete",
        "/hooks/global/%2E%2E/delete",
        "/hooks/global/%2Fetc/delete",
        "/hooks/..%2F..%2Fx/guard/delete",
        "/hooks/nowhere/guard/delete",
        "/hooks/global/linked/delete",
        "/hooks/global/private/delete",
        "/hooks/global/missing/delete",
    ] {
        let (status, _, body) = post(&hub, path, &[]).await;
        assert!(status.is_client_error(), "{path}: {status} {body}");
    }
    assert_eq!(commits(k), k_before);
    assert!(k.join("hooks/guard/hook.toml").exists());
    assert!(k.join("hooks/private/hook.toml").exists());
    assert!(k.join("skills/same/SKILL.md").exists());
    assert!(elsewhere.join("hook.toml").exists());

    // The real thing, once in Knowledge and once in a project.
    let (status, _, body) = post(&hub, "/hooks/global/guard/delete", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(!k.join("hooks/guard").exists());
    assert_eq!(commits(k), k_before + 1);
    assert_eq!(last_message(k), "Delete hook guard in Mixtape");
    let (status, _, body) = post(&hub, "/hooks/shop/lint/delete", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(!hub.shop.join(".agents/hooks/lint").exists());
    assert_eq!(commits(&hub.shop), s_before + 1);
    assert_eq!(commits(k), k_before + 1);
}

/// A hook folder holding a file git ignores, or holding nothing git keeps at all: no
/// commit could bring those files back, so the delete is refused and nothing goes.
#[tokio::test]
async fn a_hook_delete_never_loses_files_git_ignores() {
    let hub = hub();
    let k = &hub.knowledge;
    let toml = "description = \"Guard\"\nevent = \"pre-tool-use\"\nrun = \"run.sh\"\n";
    write(&k.join("hooks/guard/hook.toml"), toml);
    write(&k.join("hooks/guard/run.sh"), "#!/bin/sh\n");
    write(&k.join(".gitignore"), "*.env\n");
    git(k, &["add", "-A"]);
    git(k, &["commit", "-q", "-m", "hook"]);
    write(&k.join("hooks/guard/token.env"), "API_KEY=only-copy\n");
    write(&k.join("hooks/stash/keys.env"), "only copy\n");
    let before = commits(k);
    let (status, _, body) = post(&hub, "/hooks/global/guard/delete", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("git doesn't keep"), "{body}");
    // Not a hook Mixtape lists (no hook.toml), whatever the folder holds.
    let (status, _, body) = post(&hub, "/hooks/global/stash/delete", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert_eq!(commits(k), before);
    assert!(k.join("hooks/guard/token.env").exists());
    assert!(k.join("hooks/guard/hook.toml").exists());
    assert!(k.join("hooks/stash/keys.env").exists());
}

/// Keep in Global for a project copy git ignores (it has no history) would remove the
/// project's only record of its version, with "nothing changed" on the page: refused.
#[tokio::test]
async fn tidy_up_never_drops_a_copy_git_ignores() {
    let hub = hub();
    write(&hub.shop.join(".gitignore"), ".agents/skills/same/\n");
    git(&hub.shop, &["add", ".gitignore"]);
    git(&hub.shop, &["commit", "-q", "-m", "ignore"]);
    write(
        &hub.shop.join(".agents/skills/same/SKILL.md"),
        "---\ndescription: s\n---\nThe project's own version\n",
    );
    let page = get(&hub, "/skills/tidy").await;
    assert!(page.contains("keep-global:shop/same"), "{page}");
    let before = commits(&hub.shop);
    let (status, location, body) =
        post(&hub, "/skills/tidy", &[("d0", "keep-global:shop/same")]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{location} {body}");
    assert!(hub.shop.join(".agents/skills/same/SKILL.md").exists());
    assert_eq!(commits(&hub.shop), before);
}

/// A Private and a Public skill of one name share one switch entry; Keep in the project
/// for one of them must leave its twin's switches as they were.
#[tokio::test]
async fn tidy_up_keeps_a_twin_s_switches() {
    let hub = hub_with(true);
    write(
        &hub.knowledge.join("mixtape/placements.toml"),
        "[global.same]\noff = [\"codex\"]\n",
    );
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "codex off"]);
    write(
        &hub.shop.join(".agents/skills/same/SKILL.md"),
        "---\ndescription: project copy\n---\nProject body\n",
    );
    git(&hub.shop, &["add", "-A"]);
    git(&hub.shop, &["commit", "-q", "-m", "add shop copy"]);
    let page = get(&hub, "/skills/tidy").await;
    assert!(page.contains("keep-project:shop/same"), "{page}");
    let (status, _, body) = post(&hub, "/skills/tidy", &[("d0", "keep-project:shop/same")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        !hub.home.join("Skills/same").exists(),
        "the Public copy goes"
    );
    assert!(
        hub.knowledge.join("skills/same/SKILL.md").exists(),
        "the Private twin stays"
    );
    let text = fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
    assert!(
        text.contains("codex"),
        "the Private twin keeps Codex off: {text}"
    );
}
