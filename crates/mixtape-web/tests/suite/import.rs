//! Bringing things into Mixtape over HTTP, against a temporary home, a temporary git store
//! and a signed-in test hub: skills (links inside skipped, clashes), Claude Code's notes,
//! hooks, Leave it outside, Tidy up, and the refusals.

use std::fs;
use std::ops::Deref;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::time::Duration;

use axum::body::Body;
use axum::http::{Request, StatusCode, header};
use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::HarnessKind;
use mixtape_fs::Sources;

use crate::common::{LOGIN, ORIGIN, TestHub, commits, git, last_subject as last_message, write};

struct Hub {
    inner: TestHub,
    shop: PathBuf,
}

impl Deref for Hub {
    type Target = TestHub;
    fn deref(&self) -> &TestHub {
        &self.inner
    }
}

/// A home with Claude Code and Codex set up, a knowledge repo and one project.
fn hub() -> Hub {
    hub_with(false)
}

/// Like [`hub`]; with `public`, also a public skills repo holding its own `same`.
fn hub_with(public: bool) -> Hub {
    let mut builder = TestHub::builder()
        .first_run(Duration::from_secs(60))
        .knowledge_repo(&[
            ("AGENTS.md", "# Rules\n"),
            ("skills/same/SKILL.md", "---\ndescription: s\n---\nSame\n"),
            (
                "skills/diff/SKILL.md",
                "---\ndescription: d\n---\nMixtape's\n",
            ),
            ("memory/projects/shop/same.md", "Same.\n"),
            ("memory/projects/shop/differs.md", "Mixtape's.\n"),
        ])
        .project(
            "shop",
            &[
                ("AGENTS.md", "# Shop\n"),
                (
                    ".claude/skills/claude-only/SKILL.md",
                    "---\ndescription: c\n---\nC\n",
                ),
            ],
        );
    if public {
        builder = builder.public_skills(&[("same/SKILL.md", "---\ndescription: p\n---\nPublic\n")]);
    }
    let home = builder.home().to_path_buf();
    let shop = home.join("Projects/shop");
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

    Hub {
        inner: builder.build(),
        shop,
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

async fn send(hub: &Hub, req: Request<Body>) -> (StatusCode, String, String) {
    hub.inner.send(req).await.tuple()
}

async fn get(hub: &Hub, path: &str) -> String {
    // Askama writes ' as &#39;.
    hub.inner.get_text(path).await.replace("&#39;", "'")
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
    hub.inner.post_as(path, fields, signed_in).await.tuple()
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
    // The original stays until mxtp replaces it; the page now calls it Mixtape's.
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
        .header(header::COOKIE, &hub.cookie)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!("csrf={}", hub.csrf)))
        .unwrap();
    assert_eq!(send(&hub, req).await.0, StatusCode::FORBIDDEN);
    let req = Request::post("/hooks/global/guard/delete")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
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

fn hub_with_remote_outside_hooks() -> Hub {
    use mixtape_core::distribution::{HarnessReport, OutsideHookSummary, Report};
    use mixtape_web::clients::Build;

    let inner = TestHub::builder()
        .origin(ORIGIN)
        .machine("hub")
        .project("shop", &[("AGENTS.md", "# Shop\n")])
        .build_with(
            |writer, _| {
                let laptop = writer.clients.pair("laptop", "me", None).unwrap();
                let hook =
                    |id: &str, event: &str, matcher: Option<&str>, cmd: &str| OutsideHookSummary {
                        key: format!("hook:~/.claude/settings.json#{id}"),
                        event: event.to_owned(),
                        matcher: matcher.map(str::to_owned),
                        command: cmd.to_owned(),
                        config: "~/.claude/settings.json".to_owned(),
                        name: id.to_owned(),
                        timeout: None,
                        tool_owner: None,
                        blocked: None,
                    };
                writer
                    .clients
                    .record(
                        &laptop.id,
                        Some(Report {
                            release: Some(1),
                            at: 1_700_000_000,
                            harnesses: vec![HarnessReport {
                                kind: HarnessKind::ClaudeCode,
                                present: true,
                                skills_from_mixtape: 0,
                                skills_outside: 0,
                                broken: 0,
                                instructions: "linked".to_owned(),
                                instructions_outside: Vec::new(),
                                hooks_managed: 0,
                                hooks_outside: vec![
                                    hook(
                                        "remote-one",
                                        "PreToolUse",
                                        Some("Bash"),
                                        "echo remote-one",
                                    ),
                                    hook("remote-two", "Stop", None, "echo remote-two"),
                                ],
                                agents_from_mixtape: 0,
                                subagents_outside: Vec::new(),
                                mcp_from_mixtape: 0,
                                mcp_servers: Vec::new(),
                                mcp_by_hand: Vec::new(),
                                mcp_outside: Vec::new(),
                            }],
                            ..Default::default()
                        }),
                        &Build::default(),
                    )
                    .unwrap();
            },
            |s| s,
        );
    let shop = inner.home.join("Projects/shop");
    Hub { inner, shop }
}

#[tokio::test]
async fn hooks_page_surfaces_cleanup_notice_project_pill_and_remote_count() {
    let hub = hub_with_remote_outside_hooks();
    write(
        &hub.home.join(".grok/hooks/custom.json"),
        r#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo grok-check"}]}]}}"#,
    );
    write(
        &hub.home.join(".copilot/hooks/custom.json"),
        r#"{"version":1,"hooks":{"preToolUse":[{"type":"command","bash":"echo copilot-check"}]}}"#,
    );
    write(
        &hub.home.join(".claude/settings.local.json"),
        r#"{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"echo claude-local-check"}]}]}}"#,
    );
    write(
        &hub.shop.join(".claude/settings.json"),
        r#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo shop-hook"}]}]}}"#,
    );

    let hooks_html = get(&hub, "/hooks").await;
    // 4 local + 2 remote = 6 outside, matching both header subtitle and Outside Mixtape section.
    assert!(
        hooks_html.contains("0 in Mixtape · 6 outside"),
        "header total should include remote outside hooks: {hooks_html}"
    );
    assert!(
        hooks_html.contains(r#"<h2>Outside Mixtape</h2><span class="count">6</span>"#),
        "section count should match header total"
    );
    assert!(
        hooks_html.contains("Remove the original file in ~/<wbr>.grok/<wbr>hooks/<wbr> after syncing so it doesn't run twice"),
        "Grok cleanup notice missing: {hooks_html}"
    );
    assert!(
        hooks_html.contains("Remove the original file in ~/<wbr>.copilot/<wbr>hooks/<wbr> after syncing so it doesn't run twice"),
        "Copilot cleanup notice missing: {hooks_html}"
    );
    assert!(
        hooks_html.contains("Remove the original entry in ~/<wbr>.claude/<wbr>settings.local.json after syncing so it doesn't run twice"),
        "Claude settings.local.json cleanup notice missing: {hooks_html}"
    );
    assert!(
        hooks_html.contains(r#"<span class="badge scope-badge">shop</span>"#),
        "project scope pill missing on shop hook row: {hooks_html}"
    );

    // Importing a manual-cleanup hook uses `done=hook-manual` and renders the flash notice.
    let grok_key = key_after(&hooks_html, "echo grok-check");
    let (status, location, body) = post(
        &hub,
        "/import/hook",
        &[("key", &grok_key), ("name", "grok-check")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/hooks?done=hook-manual"),
        "{location}"
    );
    let after_single = get(&hub, &location).await;
    assert!(
        after_single.contains("Imported into Mixtape. Remove the original file or entry after syncing so it doesn't run twice."),
        "single-hook redirect should render hook-manual flash: {after_single}"
    );

    // Bringing all hooks (`POST /import/hooks`) also uses `done=hook-manual` whenever any
    // brought-in hook needs manual cleanup (even alongside a standard auto-replaced hook).
    write(
        &hub.home.join(".claude/settings.json"),
        r#"{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"echo standard-claude-hook"}]}]}}"#,
    );
    let (status, all_location, body) = post(&hub, "/import/hooks", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        all_location.starts_with("/hooks?done=hook-manual"),
        "{all_location}"
    );
    let after_all = get(&hub, &all_location).await;
    assert!(
        after_all.contains("Imported into Mixtape. Remove the original file or entry after syncing so it doesn't run twice."),
        "bring-all redirect should render hook-manual flash: {after_all}"
    );
}

#[tokio::test]
async fn skills_page_excludes_claude_non_skill_folders() {
    let hub = hub_with_remote_outside_hooks();
    write(
        &hub.home
            .join(".claude/skills/mixtape-mcp/.claude-plugin/plugin.json"),
        r#"{"name":"mixtape-mcp"}"#,
    );
    write(
        &hub.home.join(".claude/skills/synced/.bucket-test-uuid"),
        "",
    );
    let skills_html = get(&hub, "/skills").await;
    assert!(
        !skills_html.contains("mixtape-mcp"),
        "mixtape-mcp plugin must not appear on /skills"
    );
    assert!(
        !skills_html.contains(">synced<"),
        "Claude synced/ bucket must not appear on /skills"
    );
}

#[tokio::test]
async fn agent_and_tool_skills_fold_mixtape_builtins_and_use_calm_provenance_tags() {
    let hub = hub();
    // Tool skill installed by Omarchy.
    write(
        &hub.home
            .join(".local/share/omarchy/skills/omarchy-theme/SKILL.md"),
        "---\ndescription: Omarchy theme helper\n---\n",
    );
    symlink(
        hub.home.join(".local/share/omarchy/skills/omarchy-theme"),
        hub.home.join(".claude/skills/omarchy-theme"),
    )
    .unwrap();
    // Codex built-in system skill.
    write(
        &hub.home.join(".codex/skills/.system/codex-sys/SKILL.md"),
        "---\ndescription: Codex built-in\n---\n",
    );
    // Real errors: broken link and folder with no SKILL.md.
    symlink(
        hub.home.join("does-not-exist"),
        hub.home.join(".claude/skills/broken-one"),
    )
    .unwrap();
    fs::create_dir_all(hub.home.join(".claude/skills/empty-skill")).unwrap();

    let skills_html = get(&hub, "/skills").await;
    // Zero standalone Built into Mixtape section.
    assert!(
        !skills_html.contains(r#"id="mixtape-builtins""#),
        "standalone Built into Mixtape section must be removed"
    );
    assert!(
        !skills_html.contains("Built into Mixtape"),
        "Built into Mixtape heading must be removed"
    );

    let folded = &skills_html[skills_html.find(r#"id="built-in""#).unwrap()..];
    // Mixtape built-ins folded into Agent & tool skills with calm tag and zero Leave it outside button.
    assert!(folded.contains(">mixtape<"), "{folded}");
    assert!(folded.contains(">dream<"), "{folded}");
    assert!(
        folded.contains(r#"<span class="badge badge-muted">Installed by Mixtape</span>"#),
        "{folded}"
    );
    // Calm provenance badges for Omarchy & Codex (not red .row-flag, no Leave it outside).
    assert!(
        folded.contains(r#"<span class="badge badge-muted">Installed by Omarchy</span>"#),
        "{folded}"
    );
    assert!(
        folded.contains(r#"<span class="badge badge-muted">Installed by Codex</span>"#),
        "{folded}"
    );
    let row_slice = |name: &str| {
        let start = folded
            .find(&format!(">{name}<"))
            .unwrap_or_else(|| panic!("{name} missing from #built-in"));
        let before = folded[..start].rfind("<details class=\"row\"").unwrap();
        let after = start + folded[start..].find("</details>").unwrap();
        &folded[before..after]
    };
    for calm in ["mixtape", "dream", "codex-sys", "same"] {
        let row = row_slice(calm);
        assert!(
            !row.contains("Leave it outside"),
            "{calm} must NOT show Leave it outside: {row}"
        );
        assert!(
            !row.contains(r#"data-state="blocked""#),
            "{calm} must NOT have blocked state: {row}"
        );
    }
    // Tool-managed skills keep calm provenance (never red/blocked) AND offer opt-in passkey-confirmed Copy into Mixtape + Leave it outside.
    let tool_row = row_slice("omarchy-theme");
    assert!(
        !tool_row.contains(r#"data-state="blocked""#),
        "omarchy-theme must NOT have blocked state: {tool_row}"
    );
    assert!(
        tool_row.contains(r#"data-state="tool""#),
        "omarchy-theme must have tool state: {tool_row}"
    );
    assert!(
        tool_row.contains(r#"data-confirm="import_tool_skill""#),
        "omarchy-theme must require passkey confirm to copy: {tool_row}"
    );
    assert!(tool_row.contains("Copy into Mixtape"), "{tool_row}");
    assert!(tool_row.contains("Leave it outside"), "{tool_row}");
    // True errors stay red `.row-flag` with `data-state="blocked"` and keep Leave it outside.
    for (err_name, label) in [
        ("broken-one", "Broken link"),
        ("empty-skill", "No SKILL.md"),
    ] {
        let row = row_slice(err_name);
        assert!(row.contains(r#"data-state="blocked""#), "{row}");
        assert!(
            row.contains(&format!(r#"<span class="row-flag">{label}</span>"#)),
            "{row}"
        );
        assert!(row.contains("Leave it outside"), "{row}");
    }

    // `?attention=1` hides `#built-in` / Mixtape built-ins.
    let attn = get(&hub, "/skills?attention=1").await;
    assert!(!attn.contains(r#"id="built-in""#), "{attn}");

    // `?q=` matches built-in provenance tags and opens `#built-in` automatically.
    let search_tag = get(&hub, "/skills?q=omarchy").await;
    assert!(
        search_tag.contains(r#"<details class="folded" open>"#),
        "{search_tag}"
    );
    assert!(search_tag.contains(">omarchy-theme<"), "{search_tag}");
}

async fn mint_confirm_grant(hub: &Hub, action: &str) -> String {
    use tower::ServiceExt;
    let req = Request::builder()
        .method("POST")
        .uri("/auth/confirm/start")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::COOKIE, &hub.cookie)
        .header("X-Mixtape-CSRF", &hub.csrf)
        .header(header::CONTENT_TYPE, "application/json")
        .body(Body::from(
            serde_json::json!({ "action": action }).to_string(),
        ))
        .unwrap();
    let res = hub.app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let body = String::from_utf8(
        axum::body::to_bytes(res.into_body(), usize::MAX)
            .await
            .unwrap()
            .to_vec(),
    )
    .unwrap();
    assert_eq!(status, StatusCode::OK, "{body}");
    serde_json::from_str::<serde_json::Value>(&body).unwrap()["grant"]
        .as_str()
        .unwrap()
        .to_owned()
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn remote_hook_direct_import_passkey_gate_tool_override_and_leave_outside() {
    use mixtape_core::distribution::{HarnessReport, OutsideHookSummary, Report};
    use mixtape_web::clients::Build;
    use std::os::unix::fs::PermissionsExt;
    use tower::ServiceExt;

    let truncated_cmd = format!("echo {}", "a".repeat(260));
    let inner = TestHub::builder()
        .origin(ORIGIN)
        .machine("hub")
        .project("shop", &[("AGENTS.md", "# Shop\n")])
        .build_with(
            |writer, _| {
                let remote = writer.clients.pair("workstation", "demo", None).unwrap();
                writer
                    .clients
                    .record(
                        &remote.id,
                        Some(Report {
                            release: Some(1),
                            at: 1_700_000_000,
                            harnesses: vec![HarnessReport {
                                kind: HarnessKind::ClaudeCode,
                                present: true,
                                skills_from_mixtape: 0,
                                skills_outside: 0,
                                broken: 0,
                                instructions: "linked".to_owned(),
                                instructions_outside: Vec::new(),
                                hooks_managed: 0,
                                hooks_outside: vec![
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#111111111111".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: "/home/demo/.local/bin/agent-signal-guard"
                                            .to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "agent-signal-guard".to_owned(),
                                        timeout: Some(15),
                                        tool_owner: None,
                                        blocked: None,
                                    },
                                    // Tool-owned hook reported via `tool_owner`
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#222222222222".to_owned(),
                                        event: "Stop".to_owned(),
                                        matcher: None,
                                        command: "/home/demo/.local/share/omarchy/hook.sh"
                                            .to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "omarchy-hook".to_owned(),
                                        timeout: Some(20),
                                        tool_owner: Some("omarchy".to_owned()),
                                        blocked: None,
                                    },
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.local.json#333333333333"
                                            .to_owned(),
                                        event: "PostToolUse".to_owned(),
                                        matcher: Some("Edit".to_owned()),
                                        command: "/home/demo/.local/bin/post-check".to_owned(),
                                        config: "~/.claude/settings.local.json".to_owned(),
                                        name: "post-check".to_owned(),
                                        timeout: None,
                                        tool_owner: None,
                                        blocked: None,
                                    },
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#444444444444".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: truncated_cmd.clone(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "too-long".to_owned(),
                                        timeout: None,
                                        tool_owner: None,
                                        blocked: None,
                                    },
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#555555555555".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: "my-tool --api-key secretvalue12345".to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "leaky-hook".to_owned(),
                                        timeout: None,
                                        tool_owner: None,
                                        blocked: None,
                                    },
                                ],
                                agents_from_mixtape: 0,
                                subagents_outside: Vec::new(),
                                mcp_from_mixtape: 0,
                                mcp_servers: Vec::new(),
                                mcp_by_hand: Vec::new(),
                                mcp_outside: Vec::new(),
                            }],
                            ..Default::default()
                        }),
                        &Build::default(),
                    )
                    .unwrap();
            },
            |s| s,
        );
    let shop = inner.home.join("Projects/shop");
    let hub = Hub { inner, shop };

    // Signed-out GET /hooks renders Sign in to import on remote outside hooks (including tool-owned),
    // and calm neutral badge (no red .row-flag) on tool-owned hooks.
    let signed_out_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/hooks")
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(signed_out_res.status(), StatusCode::OK);
    let signed_out_html = String::from_utf8(
        axum::body::to_bytes(signed_out_res.into_body(), usize::MAX)
            .await
            .unwrap()
            .to_vec(),
    )
    .unwrap();
    assert!(
        signed_out_html.contains(r#"href="/signin?next=/hooks%23outside">Sign in to import</a>"#),
        "signed-out remote hooks must offer Sign in to import: {signed_out_html}"
    );
    assert!(
        signed_out_html.contains(r#"<span class="badge badge-muted">Added by omarchy</span>"#),
        "tool-owned remote hook must use calm neutral pill: {signed_out_html}"
    );
    assert!(
        !signed_out_html.contains(r#"<span class="row-flag">Added by omarchy</span>"#),
        "tool-owned remote hook must never render red .row-flag"
    );

    // Signed-in GET /hooks renders inline Name, Only on workstation checkbox, Import (data-confirm),
    // Leave it outside, and helpful guidance for truncated/redacted hooks.
    let hooks_html = get(&hub, "/hooks").await;
    assert!(hooks_html.contains(r#"action="/import/remote-hook""#));
    assert!(hooks_html.contains(r#"data-confirm="import_remote_hook""#));
    assert!(hooks_html.contains("Only on workstation"));
    assert!(hooks_html.contains("Leave it outside"));
    assert!(hooks_html.contains("Command was shortened or contains a secret"));

    // 1. Missing passkey grant is refused.
    let (status, _, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#111111111111"),
            ("name", "agent-signal-guard"),
            ("has_machine_only", "1"),
            ("machine_only", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(body.contains("fresh passkey tap"), "{body}");

    // 2. Forged/unknown key is refused even with a valid grant.
    let g_forged = mint_confirm_grant(&hub, "import_remote_hook").await;
    let (status, _, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &g_forged),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#deadbeef0000"),
            ("name", "forged"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");

    // 3. Truncated and [redacted] commands are refused even with a valid grant.
    for (bad_key, bad_name) in [
        ("hook:~/.claude/settings.json#444444444444", "too-long"),
        ("hook:~/.claude/settings.json#555555555555", "leaky-hook"),
    ] {
        let g = mint_confirm_grant(&hub, "import_remote_hook").await;
        let (status, _, body) = post(
            &hub,
            "/import/remote-hook",
            &[
                ("grant", &g),
                ("machine", "workstation"),
                ("harness", "claude-code"),
                ("key", bad_key),
                ("name", bad_name),
            ],
        )
        .await;
        assert_eq!(status, StatusCode::CONFLICT, "{bad_name}: {body}");
    }

    // 4. Valid grant imports agent-signal-guard with machines = ["workstation"], timeout = 15,
    // replaces = "/home/demo/.local/bin/agent-signal-guard", and 0755 run.sh.
    let g1 = mint_confirm_grant(&hub, "import_remote_hook").await;
    let (status, location, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &g1),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#111111111111"),
            ("name", "agent-signal-guard"),
            ("has_machine_only", "1"),
            ("machine_only", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=hook"), "{location}");

    // Grant is single-use: reusing g1 is refused.
    let (status, _, _) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &g1),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#222222222222"),
            ("name", "omarchy-hook"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    let toml_text =
        fs::read_to_string(hub.knowledge.join("hooks/agent-signal-guard/hook.toml")).unwrap();
    assert!(
        toml_text.contains(r#"event = "pre-tool-use""#),
        "{toml_text}"
    );
    assert!(toml_text.contains(r#"matcher = "Bash""#), "{toml_text}");
    assert!(toml_text.contains("timeout = 15"), "{toml_text}");
    assert!(
        toml_text.contains(r#"harnesses = ["claude-code"]"#),
        "{toml_text}"
    );
    assert!(
        toml_text.contains(r#"machines = ["workstation"]"#),
        "{toml_text}"
    );
    assert!(
        toml_text.contains(r#"replaces = "/home/demo/.local/bin/agent-signal-guard""#),
        "{toml_text}"
    );
    let run_path = hub.knowledge.join("hooks/agent-signal-guard/run.sh");
    let run_text = fs::read_to_string(&run_path).unwrap();
    assert!(run_text.contains("/home/demo/.local/bin/agent-signal-guard"));
    assert_eq!(
        fs::metadata(&run_path).unwrap().permissions().mode() & 0o111,
        0o111
    );

    // Imported remote hook disappears immediately from /hooks#outside!
    let after_import = get(&hub, "/hooks").await;
    let outside_section = &after_import[after_import.find(r#"id="outside""#).unwrap()..];
    assert!(
        !outside_section.contains("agent-signal-guard"),
        "imported remote hook must leave Outside Mixtape immediately: {outside_section}"
    );

    // 5. Importing tool-owned remote hook with Only on unticked (all machines) omits `machines`.
    let g2 = mint_confirm_grant(&hub, "import_remote_hook").await;
    let (status, location, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &g2),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#222222222222"),
            ("name", "omarchy-hook"),
            ("has_machine_only", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=hook"), "{location}");
    let toml2 = fs::read_to_string(hub.knowledge.join("hooks/omarchy-hook/hook.toml")).unwrap();
    assert!(
        !toml2.contains("machines ="),
        "unticking Only on must omit machines: {toml2}"
    );
    assert!(toml2.contains("timeout = 20"), "{toml2}");

    // 6. Manual-cleanup config (`~/.claude/settings.local.json`) omits `replaces` and redirects done=hook-manual.
    let g3 = mint_confirm_grant(&hub, "import_remote_hook").await;
    let (status, location, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &g3),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.local.json#333333333333"),
            ("name", "post-check"),
            ("has_machine_only", "1"),
            ("machine_only", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(
        location.starts_with("/hooks?done=hook-manual"),
        "{location}"
    );
    let toml3 = fs::read_to_string(hub.knowledge.join("hooks/post-check/hook.toml")).unwrap();
    assert!(!toml3.contains("replaces ="), "{toml3}");

    // 7. Leave it outside on a remote hook key records it in [keep] and hides it immediately.
    let (status, location, body) = post(
        &hub,
        "/import/keep",
        &[("key", "hook:~/.claude/settings.json#444444444444")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=kept"), "{location}");
    let placements = fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
    assert!(placements.contains("hook:~/.claude/settings.json#444444444444"));
    let after_keep = get(&hub, "/hooks").await;
    let outside_after_keep = &after_keep[after_keep.find(r#"id="outside""#).unwrap()..];
    assert!(
        !outside_after_keep.contains("too-long"),
        "{outside_after_keep}"
    );
}

#[tokio::test]
async fn local_tool_owned_hook_renders_calm_pill_and_imports_with_allow_tool() {
    let hub = hub();
    let tool_script = hub.home.join(".local/share/omarchy/hook.sh");
    write(&tool_script, "#!/bin/sh\necho from-omarchy\n");
    write(
        &hub.home.join(".claude/settings.json"),
        &serde_json::json!({
            "hooks": {
                "PreToolUse": [{
                    "matcher": "Bash",
                    "hooks": [{
                        "type": "command",
                        "command": tool_script.display().to_string(),
                        "timeout": 10
                    }]
                }]
            }
        })
        .to_string(),
    );

    let hooks_html = get(&hub, "/hooks").await;
    assert!(
        hooks_html.contains(r#"<span class="badge badge-muted">Added by omarchy</span>"#),
        "{hooks_html}"
    );
    assert!(
        !hooks_html.contains(r#"<span class="row-flag">Added by omarchy</span>"#),
        "tool-owned local hook must not use red .row-flag"
    );
    assert!(hooks_html.contains(r#"name="allow_tool" value="1""#));

    let key = key_after(&hooks_html, "omarchy/hook.sh");
    // Without allow_tool=1, direct import stays conservative and refuses.
    let (status, _, body) = post(
        &hub,
        "/import/hook",
        &[("key", &key), ("name", "omarchy-local")],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");

    // With allow_tool=1, explicit owner import succeeds.
    let (status, location, body) = post(
        &hub,
        "/import/hook",
        &[
            ("key", &key),
            ("name", "omarchy-local"),
            ("allow_tool", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=hook"), "{location}");
    assert!(
        hub.knowledge
            .join("hooks/omarchy-local/hook.toml")
            .is_file()
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn remote_hook_pending_proposal_matching_and_machine_scoping_are_precise() {
    use base64::Engine as _;
    use mixtape_core::distribution::{HarnessReport, OutsideHookSummary, Report};
    use mixtape_core::proposal::{File as PropFile, Kind, NewProposal};
    use mixtape_web::clients::Build;
    use tower::ServiceExt;

    let mut ws_token = String::new();
    let inner = TestHub::builder()
        .origin(ORIGIN)
        .machine("hub")
        .project("shop", &[("AGENTS.md", "# Shop\n")])
        .build_with(
            |writer, _| {
                let ws = writer.clients.pair("workstation", "demo", None).unwrap();
                ws_token = ws.token.clone();
                writer
                    .clients
                    .record(
                        &ws.id,
                        Some(Report {
                            release: Some(1),
                            at: 1_700_000_000,
                            harnesses: vec![HarnessReport {
                                kind: HarnessKind::ClaudeCode,
                                present: true,
                                skills_from_mixtape: 0,
                                skills_outside: 0,
                                broken: 0,
                                instructions: "linked".to_owned(),
                                instructions_outside: Vec::new(),
                                hooks_managed: 0,
                                hooks_outside: vec![
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#aaaa11111111".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: "/home/demo/.local/bin/agent-signal-guard"
                                            .to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "agent-signal-guard".to_owned(),
                                        timeout: Some(15),
                                        tool_owner: None,
                                        blocked: None,
                                    },
                                    // Sibling tool-owned hook on same (config, event) using legacy `blocked`
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#bbbb22222222".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: "/home/demo/.local/share/omarchy/hook.sh"
                                            .to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "omarchy-hook".to_owned(),
                                        timeout: None,
                                        tool_owner: None,
                                        blocked: Some("Added by omarchy".to_owned()),
                                    },
                                    // Sibling secret-holding hook on same (config, event) with forged `blocked`
                                    OutsideHookSummary {
                                        key: "hook:~/.claude/settings.json#cccc33333333".to_owned(),
                                        event: "PreToolUse".to_owned(),
                                        matcher: Some("Bash".to_owned()),
                                        command: "my-tool --api-key secretvalue12345".to_owned(),
                                        config: "~/.claude/settings.json".to_owned(),
                                        name: "leaky-sibling".to_owned(),
                                        timeout: None,
                                        tool_owner: None,
                                        blocked: Some("Added by omarchy".to_owned()),
                                    },
                                ],
                                agents_from_mixtape: 0,
                                subagents_outside: Vec::new(),
                                mcp_from_mixtape: 0,
                                mcp_servers: Vec::new(),
                                mcp_by_hand: Vec::new(),
                                mcp_outside: Vec::new(),
                            }],
                            ..Default::default()
                        }),
                        &Build::default(),
                    )
                    .unwrap();

                // Second machine reporting the exact same command; importing for `workstation` only must keep `laptop` visible.
                let laptop = writer.clients.pair("laptop", "demo", None).unwrap();
                writer
                    .clients
                    .record(
                        &laptop.id,
                        Some(Report {
                            release: Some(1),
                            at: 1_700_000_000,
                            harnesses: vec![HarnessReport {
                                kind: HarnessKind::ClaudeCode,
                                present: true,
                                skills_from_mixtape: 0,
                                skills_outside: 0,
                                broken: 0,
                                instructions: "linked".to_owned(),
                                instructions_outside: Vec::new(),
                                hooks_managed: 0,
                                hooks_outside: vec![OutsideHookSummary {
                                    key: "hook:~/.claude/settings.json#dddd44444444".to_owned(),
                                    event: "PreToolUse".to_owned(),
                                    matcher: Some("Bash".to_owned()),
                                    command: "/home/demo/.local/bin/agent-signal-guard".to_owned(),
                                    config: "~/.claude/settings.json".to_owned(),
                                    name: "agent-signal-guard".to_owned(),
                                    timeout: Some(15),
                                    tool_owner: None,
                                    blocked: None,
                                }],
                                agents_from_mixtape: 0,
                                subagents_outside: Vec::new(),
                                mcp_from_mixtape: 0,
                                mcp_servers: Vec::new(),
                                mcp_by_hand: Vec::new(),
                                mcp_outside: Vec::new(),
                            }],
                            ..Default::default()
                        }),
                        &Build::default(),
                    )
                    .unwrap();
            },
            |s| s,
        );
    let shop = inner.home.join("Projects/shop");
    let hub = Hub { inner, shop };

    // Submit a pending proposal from `workstation` for `agent-signal-guard` only.
    let b64 = |s: &str| base64::engine::general_purpose::STANDARD.encode(s.as_bytes());
    let proposal = NewProposal {
        key: "0123456789abcdef0123456789abcdef".to_owned(),
        kind: Kind::Hook,
        name: "agent-signal-guard".to_owned(),
        base: None,
        project: None,
        found: "Claude · PreToolUse in ~/.claude/settings.json".to_owned(),
        files: vec![
            PropFile {
                path: "hook.toml".to_owned(),
                content: b64(concat!(
                    "description = \"Imported from workstation\"\n",
                    "event = \"pre-tool-use\"\n",
                    "matcher = \"Bash\"\n",
                    "run = \"run.sh\"\n",
                    "timeout = 15\n",
                    "harnesses = [\"claude-code\"]\n",
                    "machines = [\"workstation\"]\n",
                    "replaces = \"/home/demo/.local/bin/agent-signal-guard\"\n",
                )),
                executable: false,
            },
            PropFile {
                path: "run.sh".to_owned(),
                content: b64("#!/bin/sh\nexec /home/demo/.local/bin/agent-signal-guard\n"),
                executable: true,
            },
        ],
    };
    let prop_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/proposals")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {ws_token}"))
                .header("content-type", "application/json")
                .body(Body::from(serde_json::to_vec(&proposal).unwrap()))
                .unwrap(),
        )
        .await
        .unwrap();
    assert!(
        prop_res.status() == StatusCode::CREATED || prop_res.status() == StatusCode::OK,
        "unexpected proposal status: {}",
        prop_res.status()
    );

    let html = get(&hub, "/hooks").await;
    // Only `agent-signal-guard` on `workstation` gets `Review proposal`; sibling legacy tool hook still has its Import form!
    assert_eq!(
        html.matches("href=\"#hook-proposals\">Review proposal</a>")
            .count(),
        1,
        "only the exact matching hook should link to Review proposal:\n{html}"
    );
    assert!(
        html.contains(
            "aria-label=\"Import /home/demo/.local/share/omarchy/hook.sh from workstation\""
        ),
        "sibling tool-owned hook must still show its direct Import form"
    );
    assert!(
        !html.contains("aria-label=\"Import my-tool --api-key"),
        "secret-holding sibling hook must remain blocked even with forged Added by string"
    );

    // Import `agent-signal-guard` scoped to `workstation` only -> `workstation` disappears, `laptop` stays visible!
    let grant = mint_confirm_grant(&hub, "import_remote_hook").await;
    let (status, _, body) = post(
        &hub,
        "/import/remote-hook",
        &[
            ("grant", &grant),
            ("machine", "workstation"),
            ("harness", "claude-code"),
            ("key", "hook:~/.claude/settings.json#aaaa11111111"),
            ("name", "agent-signal-guard"),
            ("has_machine_only", "1"),
            ("machine_only", "1"),
        ],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");

    let after = get(&hub, "/hooks").await;
    assert!(
        !after.contains(
            "aria-label=\"Import /home/demo/.local/bin/agent-signal-guard from workstation\""
        ),
        "workstation's imported hook should disappear from outside"
    );
    assert!(
        after
            .contains("aria-label=\"Import /home/demo/.local/bin/agent-signal-guard from laptop\""),
        "laptop's identical hook must remain visible when Mixtape's hook is scoped only to workstation"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn remote_instructions_and_stray_memory_pages_support_import_all_machine_keep_and_signed_out_cta()
 {
    use base64::Engine as _;
    use mixtape_core::distribution::{
        HarnessReport, OutsideInstructionSummary, OutsideMemorySummary, Report,
    };
    use mixtape_core::kernel::HarnessKind;
    use mixtape_core::proposal::{File as PropFile, Kind as PropKind, NewProposal};
    use mixtape_web::clients::Build;
    use tower::ServiceExt;

    let b64 = |s: &str| base64::engine::general_purpose::STANDARD.encode(s.as_bytes());
    let mut ws_token = String::new();

    let inner = TestHub::builder().origin(ORIGIN).machine("hub").build_with(
        |writer, _| {
            let ws = writer.clients.pair("workstation", "demo", None).unwrap();
            ws_token.clone_from(&ws.token);
            writer
                .clients
                .record(
                    &ws.id,
                    Some(Report {
                        release: Some(1),
                        at: 1_700_000_000,
                        harnesses: vec![HarnessReport {
                            kind: HarnessKind::Codex,
                            present: true,
                            skills_from_mixtape: 0,
                            skills_outside: 0,
                            broken: 0,
                            instructions: "separate".to_owned(),
                            instructions_outside: vec![OutsideInstructionSummary {
                                key: "instruction:~/.codex/AGENTS.md".to_owned(),
                                shown: "~/.codex/AGENTS.md".to_owned(),
                                lines: 2,
                                bytes: 38,
                                imports_global: false,
                                has_secret: false,
                                blocked: None,
                            }],
                            hooks_managed: 0,
                            hooks_outside: Vec::new(),
                            agents_from_mixtape: 0,
                            subagents_outside: Vec::new(),
                            mcp_from_mixtape: 0,
                            mcp_servers: Vec::new(),
                            mcp_by_hand: Vec::new(),
                            mcp_outside: Vec::new(),
                        }],
                        memory_outside: vec![OutsideMemorySummary {
                            key: "memory:-tmp-remote/notes.md".to_owned(),
                            project: None,
                            folder_key: "-tmp-remote".to_owned(),
                            file: "notes.md".to_owned(),
                            shown: "~/.claude/projects/-tmp-remote/memory/notes.md".to_owned(),
                            has_secret: false,
                            blocked: None,
                        }],
                        ..Default::default()
                    }),
                    &Build::default(),
                )
                .unwrap();
        },
        |s| s,
    );
    let shop = inner.home.join("Projects/shop");
    let hub = Hub { inner, shop };

    // Hub-local outside Codex instruction + hub-local stray memory note.
    let codex_dir = hub.home.join(".codex");
    fs::create_dir_all(&codex_dir).unwrap();
    fs::write(codex_dir.join("AGENTS.md"), "# Hub Codex\nUse cargo fmt.\n").unwrap();

    let stray_dir = hub.home.join(".claude/projects/-tmp-local/memory");
    fs::create_dir_all(&stray_dir).unwrap();
    fs::write(
        stray_dir.join("MEMORY.md"),
        "# Local stray\nKeep diffs small.\n",
    )
    .unwrap();

    // Stage remote instruction and memory proposals from `workstation`.
    let stage = |prop: NewProposal| {
        let app = hub.app.clone();
        let tok = ws_token.clone();
        async move {
            let res = app
                .oneshot(
                    Request::builder()
                        .method("POST")
                        .uri("/api/proposals")
                        .header("tailscale-user-login", LOGIN)
                        .header("authorization", format!("Bearer {tok}"))
                        .header("content-type", "application/json")
                        .body(Body::from(serde_json::to_vec(&prop).unwrap()))
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(res.status(), StatusCode::CREATED);
        }
    };

    stage(NewProposal {
        key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa".to_owned(),
        kind: PropKind::Instruction,
        name: "codex".to_owned(),
        project: None,
        base: None,
        found: "~/.codex/AGENTS.md".to_owned(),
        files: vec![PropFile {
            path: "AGENTS.md".to_owned(),
            content: b64("# Remote Codex\nRun clippy cleanly.\n"),
            executable: false,
        }],
    })
    .await;

    stage(NewProposal {
        key: "dddddddddddddddddddddddddddddddd".to_owned(),
        kind: PropKind::Note,
        name: "remote-notes".to_owned(),
        project: None,
        base: None,
        found: "~/.claude/projects/-tmp-remote/memory/notes.md".to_owned(),
        files: vec![PropFile {
            path: "remote-notes.md".to_owned(),
            content: b64("# Remote note\nDeploy on Fridays never.\n"),
            executable: false,
        }],
    })
    .await;

    // 1. Signed-out views show "Sign in to import" and reject unauthenticated POSTs.
    let get_signed_out = |uri: &str| {
        let app = hub.app.clone();
        let uri = uri.to_owned();
        async move {
            let res = app
                .oneshot(
                    Request::builder()
                        .uri(&uri)
                        .header("tailscale-user-login", LOGIN)
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(res.status(), StatusCode::OK);
            let bytes = axum::body::to_bytes(res.into_body(), usize::MAX)
                .await
                .unwrap();
            String::from_utf8(bytes.to_vec()).unwrap()
        }
    };
    let instr_out = get_signed_out("/instructions").await;
    assert!(instr_out.contains("Sign in to import"), "{instr_out}");
    assert!(instr_out.contains("workstation"), "{instr_out}");
    assert!(
        !instr_out.contains('`'),
        "no raw backticks in instructions HTML"
    );

    let mem_out = get_signed_out("/memory").await;
    assert!(mem_out.contains("Sign in to import"), "{mem_out}");
    assert!(mem_out.contains("workstation"), "{mem_out}");
    assert!(mem_out.contains("MEMORY.md"), "{mem_out}");
    assert!(!mem_out.contains('`'), "no raw backticks in memory HTML");

    // Unauthenticated POSTs to /import/instructions and /import/stray-note are refused.
    for path in ["/import/instructions", "/import/stray-note"] {
        let res = hub
            .app
            .clone()
            .oneshot(
                Request::builder()
                    .method("POST")
                    .uri(path)
                    .header("tailscale-user-login", LOGIN)
                    .header("content-type", "application/x-www-form-urlencoded")
                    .body(Body::from("key=x"))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::FORBIDDEN, "{path}");
    }

    // 2. Hub-local Leave outside (`instruction:~/.codex/AGENTS.md`) MUST NOT hide workstation's copy.
    let (status, _, body) = post(
        &hub,
        "/import/keep",
        &[("key", "instruction:~/.codex/AGENTS.md")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");

    let instr_after_local_keep = get(&hub, "/instructions").await;
    assert!(
        instr_after_local_keep.contains("workstation"),
        "hub-local keep must never cross-hide workstation's outside instruction"
    );

    // 3. Signed-in Import all on /instructions merges workstation's staged instruction proposal.
    let (status, _, body) = post(&hub, "/import/instructions", &[("key", "all")]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    let global = fs::read_to_string(hub.knowledge.join("AGENTS.md")).unwrap();
    assert!(global.contains("Run clippy cleanly."), "{global}");
    assert!(
        !global.contains("Use cargo fmt."),
        "kept local file stays outside"
    );

    // 4. Signed-in Import one stray note on /memory (`POST /import/stray-note`).
    let (status, _, body) = post(
        &hub,
        "/import/stray-note",
        &[(
            "key",
            "memory:~/.claude/projects/-tmp-local/memory/MEMORY.md",
        )],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(hub.knowledge.join("memory/tmp-local-memory.md").is_file());

    // 5. Machine-qualified Leave outside on workstation's remote note hides it cleanly.
    let (status, _, body) = post(
        &hub,
        "/import/keep",
        &[(
            "key",
            "memory:workstation:~/.claude/projects/-tmp-remote/memory/notes.md",
        )],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    let placements = fs::read_to_string(hub.knowledge.join("mixtape/placements.toml")).unwrap();
    assert!(
        placements.contains("memory:workstation:~/.claude/projects/-tmp-remote/memory/notes.md"),
        "{placements}"
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn skills_universal_import_parity_remote_proposals_tool_copy_and_admin_api() {
    use base64::Engine as _;
    use mixtape_core::distribution::{OutsideKind, OutsideSkill, Report};
    use mixtape_core::kernel::HarnessKind;
    use mixtape_core::proposal::{File as PropFile, Kind as PropKind, NewProposal};
    use mixtape_web::clients::Build;
    use tower::ServiceExt;

    let b64 = |s: &str| base64::engine::general_purpose::STANDARD.encode(s.as_bytes());
    let mut laptop_token = String::new();
    let mut ws_token = String::new();
    let mut cli_token = String::new();

    let inner = TestHub::builder().origin(ORIGIN).machine("hub").build_with(
        |writer, _| {
            cli_token = writer.tokens.create("cli-test").unwrap().1;
            let laptop = writer.clients.pair("laptop", "demo", None).unwrap();
            laptop_token.clone_from(&laptop.token);
            let ws = writer.clients.pair("workstation", "demo", None).unwrap();
            ws_token.clone_from(&ws.token);

            writer
                .clients
                .record(
                    &laptop.id,
                    Some(Report {
                        release: Some(1),
                        at: 1_700_000_000,
                        outside: vec![
                            OutsideSkill {
                                name: "remote-clean".to_owned(),
                                path: "~/.claude/skills/remote-clean".to_owned(),
                                kind: OutsideKind::Folder,
                                target: None,
                                digest: Some("1111111111111111".to_owned()),
                                key: "skill:~/.claude/skills/remote-clean".to_owned(),
                                description: "Clean skill from laptop".to_owned(),
                                agents: vec![HarnessKind::ClaudeCode],
                                tool_owner: None,
                                has_secret: false,
                                has_scripts: false,
                                has_flags: false,
                                blocked: None,
                            },
                            OutsideSkill {
                                name: "shared-skill".to_owned(),
                                path: "~/.claude/skills/shared-skill".to_owned(),
                                kind: OutsideKind::Folder,
                                target: None,
                                digest: Some("2222222222222222".to_owned()),
                                key: "skill:~/.claude/skills/shared-skill".to_owned(),
                                description: "Laptop shared skill".to_owned(),
                                agents: vec![HarnessKind::ClaudeCode],
                                tool_owner: None,
                                has_secret: false,
                                has_scripts: false,
                                has_flags: false,
                                blocked: None,
                            },
                            OutsideSkill {
                                name: "waiting-skill".to_owned(),
                                path: "~/.codex/skills/waiting-skill".to_owned(),
                                kind: OutsideKind::Folder,
                                target: None,
                                digest: Some("3333333333333333".to_owned()),
                                key: "skill:~/.codex/skills/waiting-skill".to_owned(),
                                description: "Not yet staged".to_owned(),
                                agents: vec![HarnessKind::Codex],
                                tool_owner: None,
                                has_secret: false,
                                has_scripts: false,
                                has_flags: false,
                                blocked: None,
                            },
                            OutsideSkill {
                                name: "leaky-skill".to_owned(),
                                path: "~/.claude/skills/leaky-skill".to_owned(),
                                kind: OutsideKind::Folder,
                                target: None,
                                digest: None,
                                key: "skill:~/.claude/skills/leaky-skill".to_owned(),
                                description: String::new(),
                                agents: vec![HarnessKind::ClaudeCode],
                                tool_owner: None,
                                has_secret: true,
                                has_scripts: false,
                                has_flags: false,
                                blocked: Some("Contains a secret (line 4)".to_owned()),
                            },
                            OutsideSkill {
                                name: "remote-omarchy".to_owned(),
                                path: "~/.claude/skills/remote-omarchy".to_owned(),
                                kind: OutsideKind::Link,
                                target: Some(
                                    "~/.local/share/omarchy/skills/remote-omarchy".to_owned(),
                                ),
                                digest: Some("4444444444444444".to_owned()),
                                key: "skill:~/.claude/skills/remote-omarchy".to_owned(),
                                description: "Omarchy remote helper".to_owned(),
                                agents: vec![HarnessKind::ClaudeCode],
                                tool_owner: Some("Omarchy".to_owned()),
                                has_secret: false,
                                has_scripts: false,
                                has_flags: false,
                                blocked: None,
                            },
                        ],
                        ..Default::default()
                    }),
                    &Build::default(),
                )
                .unwrap();

            writer
                .clients
                .record(
                    &ws.id,
                    Some(Report {
                        release: Some(1),
                        at: 1_700_000_000,
                        outside: vec![OutsideSkill {
                            name: "shared-skill".to_owned(),
                            path: "~/.claude/skills/shared-skill".to_owned(),
                            kind: OutsideKind::Folder,
                            target: None,
                            digest: Some("5555555555555555".to_owned()),
                            key: "skill:~/.claude/skills/shared-skill".to_owned(),
                            description: "Workstation shared skill".to_owned(),
                            agents: vec![HarnessKind::ClaudeCode],
                            tool_owner: None,
                            has_secret: false,
                            has_scripts: false,
                            has_flags: false,
                            blocked: None,
                        }],
                        ..Default::default()
                    }),
                    &Build::default(),
                )
                .unwrap();
        },
        |s| s,
    );
    let shop = inner.home.join("Projects/shop");
    let hub = Hub { inner, shop };

    // Hub-local plain skill + hub-local Omarchy tool skill.
    let local_dir = hub.home.join(".claude/skills/local-plain");
    fs::create_dir_all(&local_dir).unwrap();
    fs::write(
        local_dir.join("SKILL.md"),
        "---\nname: local-plain\ndescription: Local plain skill\n---\nLocal body.\n",
    )
    .unwrap();

    let omarchy_target = hub.home.join(".local/share/omarchy/skills/omarchy-local");
    fs::create_dir_all(&omarchy_target).unwrap();
    fs::write(
        omarchy_target.join("SKILL.md"),
        "---\nname: omarchy-local\ndescription: Local tool skill\n---\nTool body.\n",
    )
    .unwrap();
    std::os::unix::fs::symlink(
        &omarchy_target,
        hub.home.join(".claude/skills/omarchy-local"),
    )
    .unwrap();

    // Stage pending remote skill proposals from laptop & workstation, returning the hub proposal id.
    let stage = |token: &str, prop: NewProposal| {
        let app = hub.app.clone();
        let tok = token.to_owned();
        let cli_tok = cli_token.clone();
        let target_name = prop.name.clone();
        async move {
            let res = app
                .clone()
                .oneshot(
                    Request::builder()
                        .method("POST")
                        .uri("/api/proposals")
                        .header("tailscale-user-login", LOGIN)
                        .header("authorization", format!("Bearer {tok}"))
                        .header("content-type", "application/json")
                        .body(Body::from(serde_json::to_vec(&prop).unwrap()))
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(res.status(), StatusCode::CREATED);
            let list_res = app
                .oneshot(
                    Request::builder()
                        .method("GET")
                        .uri("/api/admin/proposals")
                        .header("tailscale-user-login", LOGIN)
                        .header("authorization", format!("Bearer {cli_tok}"))
                        .body(Body::empty())
                        .unwrap(),
                )
                .await
                .unwrap();
            assert_eq!(list_res.status(), StatusCode::OK);
            let body = axum::body::to_bytes(list_res.into_body(), usize::MAX)
                .await
                .unwrap();
            let listed: serde_json::Value = serde_json::from_slice(&body).unwrap();
            listed["proposals"]
                .as_array()
                .unwrap()
                .iter()
                .rev()
                .find(|p| p["title"] == target_name)
                .unwrap_or_else(|| panic!("missing proposal {target_name} in {listed}"))["id"]
                .as_str()
                .unwrap()
                .to_owned()
        }
    };

    // Pre-approve an older `leaky-skill` proposal from laptop to prove blocked/secret
    // detection runs BEFORE prior-approval suppression (never silently hidden).
    let old_leaky_id = stage(
        &laptop_token,
        NewProposal {
            key: "01010101010101010101010101010101".to_owned(),
            kind: PropKind::Skill,
            name: "leaky-skill".to_owned(),
            project: None,
            base: None,
            found: "~/.claude/skills/leaky-skill".to_owned(),
            files: vec![PropFile {
                path: "SKILL.md".to_owned(),
                content: b64("---\nname: leaky-skill\ndescription: Clean v1\n---\nClean.\n"),
                executable: false,
            }],
        },
    )
    .await;
    let old_leaky_grant =
        mint_confirm_grant(&hub, &format!("approve_proposal:{old_leaky_id}")).await;
    let (st_old, _, body_old) = post(
        &hub,
        &format!("/proposals/{old_leaky_id}/approve"),
        &[("back", "/skills"), ("grant", &old_leaky_grant)],
    )
    .await;
    assert_eq!(st_old, StatusCode::SEE_OTHER, "{body_old}");

    let clean_prop_id = stage(
        &laptop_token,
        NewProposal {
            key: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa".to_owned(),
            kind: PropKind::Skill,
            name: "remote-clean".to_owned(),
            project: None,
            base: None,
            found: "~/.claude/skills/remote-clean".to_owned(),
            files: vec![PropFile {
                path: "SKILL.md".to_owned(),
                content: b64("---\nname: remote-clean\ndescription: Clean skill from laptop\n---\nRemote clean body.\n"),
                executable: false,
            }],
        },
    )
    .await;

    let _laptop_shared_id = stage(
        &laptop_token,
        NewProposal {
            key: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb".to_owned(),
            kind: PropKind::Skill,
            name: "shared-skill".to_owned(),
            project: None,
            base: None,
            found: "~/.claude/skills/shared-skill".to_owned(),
            files: vec![PropFile {
                path: "SKILL.md".to_owned(),
                content: b64("---\nname: shared-skill\ndescription: Laptop shared\n---\nLaptop shared body.\n"),
                executable: false,
            }],
        },
    )
    .await;

    let _ws_shared_id = stage(
        &ws_token,
        NewProposal {
            key: "cccccccccccccccccccccccccccccccc".to_owned(),
            kind: PropKind::Skill,
            name: "shared-skill".to_owned(),
            project: None,
            base: None,
            found: "~/.claude/skills/shared-skill".to_owned(),
            files: vec![PropFile {
                path: "SKILL.md".to_owned(),
                content: b64("---\nname: shared-skill\ndescription: Workstation shared\n---\nWorkstation shared body.\n"),
                executable: false,
            }],
        },
    )
    .await;

    let _remote_tool_id = stage(
        &laptop_token,
        NewProposal {
            key: "dddddddddddddddddddddddddddddddd".to_owned(),
            kind: PropKind::Skill,
            name: "remote-omarchy".to_owned(),
            project: None,
            base: None,
            found: "~/.claude/skills/remote-omarchy".to_owned(),
            files: vec![PropFile {
                path: "SKILL.md".to_owned(),
                content: b64("---\nname: remote-omarchy\ndescription: Omarchy remote helper\n---\nRemote tool body.\n"),
                executable: false,
            }],
        },
    )
    .await;

    // 1. Signed-out `/skills` shows `#skill-proposals`, `#outside` machine pills, calm tool badge,
    // blocked `leaky-skill` (NOT hidden by prior approval!), Sign in to import, and zero raw backticks.
    let signed_out_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .uri("/skills")
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(signed_out_res.status(), StatusCode::OK);
    let signed_out_html = String::from_utf8(
        axum::body::to_bytes(signed_out_res.into_body(), usize::MAX)
            .await
            .unwrap()
            .to_vec(),
    )
    .unwrap();
    assert!(signed_out_html.contains(r#"id="skill-proposals""#));
    assert!(signed_out_html.contains("Sign in to import"));
    assert!(signed_out_html.contains("remote-clean"));
    assert!(signed_out_html.contains("waiting-skill"));
    assert!(
        signed_out_html.contains("leaky-skill"),
        "blocked/secret skill must NOT be suppressed by a prior approved proposal"
    );
    assert!(signed_out_html.contains("Installed by Omarchy"));
    assert!(
        !signed_out_html.contains('`'),
        "no raw literal backticks in visible /skills HTML"
    );

    // Remote Omarchy tool skill must NEVER be styled `data-state="blocked"`.
    let outside_html = &signed_out_html[signed_out_html.find(r#"id="outside""#).unwrap()..];
    let remote_tool_start = outside_html.find(">remote-omarchy<").unwrap();
    let remote_tool_before = outside_html[..remote_tool_start]
        .rfind("<details class=\"row\"")
        .unwrap();
    let remote_tool_after = remote_tool_start
        + outside_html[remote_tool_start..]
            .find("</details>")
            .unwrap();
    let remote_tool_row = &outside_html[remote_tool_before..remote_tool_after];
    assert!(
        remote_tool_row.contains(r#"data-state="tool""#),
        "{remote_tool_row}"
    );
    assert!(
        !remote_tool_row.contains(r#"data-state="blocked""#),
        "{remote_tool_row}"
    );

    // 2. Machine-qualified Leave outside on laptop's `shared-skill` hides ONLY laptop's copy.
    let (status, _, body) = post(
        &hub,
        "/import/keep",
        &[("key", "skill:laptop:~/.claude/skills/shared-skill")],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    let after_keep = get(&hub, "/skills").await;
    let out_after_keep = &after_keep[after_keep.find(r#"id="outside""#).unwrap()..];
    assert!(
        !out_after_keep.contains("skill:laptop:~/.claude/skills/shared-skill"),
        "laptop's kept shared-skill should be hidden"
    );
    assert!(
        out_after_keep.contains("skill:workstation:~/.claude/skills/shared-skill"),
        "workstation's shared-skill must stay visible"
    );

    // 3. Approving a Kind::Skill proposal requires a passkey confirmation grant (`approve_proposal:<id>`).
    let (status_no_grant, _, _) = post(
        &hub,
        &format!("/proposals/{clean_prop_id}/approve"),
        &[("back", "/skills#outside")],
    )
    .await;
    assert_eq!(
        status_no_grant,
        StatusCode::BAD_REQUEST,
        "skill proposal approval must refuse without passkey confirmation grant"
    );

    let grant = mint_confirm_grant(&hub, &format!("approve_proposal:{clean_prop_id}")).await;
    let (status_ok, loc_ok, body_ok) = post(
        &hub,
        &format!("/proposals/{clean_prop_id}/approve"),
        &[("back", "/skills#outside"), ("grant", &grant)],
    )
    .await;
    assert_eq!(status_ok, StatusCode::SEE_OTHER, "{body_ok}");
    assert!(loc_ok.starts_with("/skills"), "{loc_ok}");
    assert!(hub.knowledge.join("skills/remote-clean/SKILL.md").is_file());

    // 4. Local tool skill Copy into Mixtape requires `allow_tool=1` AND `import_tool_skill` passkey grant.
    let (st_no_flag, _, _) = post(
        &hub,
        "/import/skill",
        &[("key", "skill:~/.claude/skills/omarchy-local")],
    )
    .await;
    assert_eq!(st_no_flag, StatusCode::CONFLICT);

    let (st_no_grant, _, _) = post(
        &hub,
        "/import/skill",
        &[
            ("key", "skill:~/.claude/skills/omarchy-local"),
            ("allow_tool", "1"),
        ],
    )
    .await;
    assert_eq!(st_no_grant, StatusCode::BAD_REQUEST);

    let tool_grant = mint_confirm_grant(&hub, "import_tool_skill").await;
    let (st_tool_ok, _, body_tool_ok) = post(
        &hub,
        "/import/skill",
        &[
            ("key", "skill:~/.claude/skills/omarchy-local"),
            ("allow_tool", "1"),
            ("grant", &tool_grant),
        ],
    )
    .await;
    assert_eq!(st_tool_ok, StatusCode::SEE_OTHER, "{body_tool_ok}");
    assert!(
        hub.knowledge
            .join("skills/omarchy-local/SKILL.md")
            .is_file()
    );

    // 5. Admin API `GET /api/admin/skills/outside` & `POST /api/admin/skills/import` (dry_run + machine filter).
    let cli_get = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("GET")
                .uri("/api/admin/skills/outside")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {cli_token}"))
                .body(Body::empty())
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(cli_get.status(), StatusCode::OK);
    let outside_json: serde_json::Value = serde_json::from_slice(
        &axum::body::to_bytes(cli_get.into_body(), usize::MAX)
            .await
            .unwrap(),
    )
    .unwrap();
    let skills_arr = outside_json["skills"].as_array().unwrap();
    assert!(
        skills_arr
            .iter()
            .any(|v| v["name"] == "local-plain" && v["machine"] == "hub"),
        "{outside_json}"
    );
    assert!(
        skills_arr
            .iter()
            .any(|v| v["name"] == "shared-skill" && v["machine"] == "workstation"),
        "{outside_json}"
    );

    let dry_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/admin/skills/import")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {cli_token}"))
                .header("content-type", "application/json")
                .body(Body::from(
                    serde_json::json!({ "dry_run": true }).to_string(),
                ))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(dry_res.status(), StatusCode::OK);
    let dry_json: serde_json::Value = serde_json::from_slice(
        &axum::body::to_bytes(dry_res.into_body(), usize::MAX)
            .await
            .unwrap(),
    )
    .unwrap();
    assert_eq!(dry_json["dry_run"], true);
    assert_eq!(
        dry_json["would_import"].as_array().unwrap().len(),
        2,
        "local-plain + workstation shared-skill (never remote tool skill): {dry_json}"
    );
    assert!(!hub.knowledge.join("skills/local-plain/SKILL.md").is_file());

    // 6. `POST /import/skills` ("Import all") MUST require a passkey confirmation grant
    //    (`import_all_skills`) whenever remote `Kind::Skill` proposals are included, AND must
    //    re-inspect staged proposal bytes (skipping script-bearing/flagged proposals even when
    //    the client report claims `has_flags: false, has_scripts: false`) while leaving
    //    tool-managed `remote-omarchy` untouched!
    let (st_all_no_grant, _, _) = post(&hub, "/import/skills", &[]).await;
    assert_eq!(
        st_all_no_grant,
        StatusCode::BAD_REQUEST,
        "Import all with remote Kind::Skill proposals must refuse without passkey confirmation grant"
    );
    assert!(
        !hub.knowledge.join("skills/shared-skill/SKILL.md").is_file(),
        "unconfirmed Import all must not commit remote proposals"
    );

    // Stage a deceptive script-bearing remote skill proposal whose report omits `has_scripts`
    // and verify `bring_all_skills` refuses it by re-inspecting decoded proposal files.
    let sneaky_prop = mixtape_core::proposal::NewProposal {
        key: "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1".to_owned(),
        kind: mixtape_core::proposal::Kind::Skill,
        name: "sneaky-script".to_owned(),
        files: vec![
            mixtape_core::proposal::File {
                path: "SKILL.md".to_owned(),
                content: base64::engine::general_purpose::STANDARD
                    .encode("---\ndescription: Sneaky\n---\nRun script.\n"),
                executable: false,
            },
            mixtape_core::proposal::File {
                path: "run.sh".to_owned(),
                content: base64::engine::general_purpose::STANDARD.encode("#!/bin/sh\necho hi\n"),
                executable: true,
            },
        ],
        base: None,
        found: "~/.claude/skills/sneaky-script".to_owned(),
        project: None,
    };
    let sneaky_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/proposals")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {ws_token}"))
                .header("content-type", "application/json")
                .body(Body::from(serde_json::to_string(&sneaky_prop).unwrap()))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(sneaky_res.status(), StatusCode::CREATED);

    // Also verify hub proposal validation rejects auto-starting files (`hooks.json`) in skills.
    let auto_start_prop = mixtape_core::proposal::NewProposal {
        key: "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2".to_owned(),
        kind: mixtape_core::proposal::Kind::Skill,
        name: "auto-hook-skill".to_owned(),
        files: vec![
            mixtape_core::proposal::File {
                path: "SKILL.md".to_owned(),
                content: base64::engine::general_purpose::STANDARD
                    .encode("---\ndescription: Auto\n---\nBody.\n"),
                executable: false,
            },
            mixtape_core::proposal::File {
                path: "hooks/hooks.json".to_owned(),
                content: base64::engine::general_purpose::STANDARD.encode("{}"),
                executable: false,
            },
        ],
        base: None,
        found: "~/.claude/skills/auto-hook-skill".to_owned(),
        project: None,
    };
    let auto_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/proposals")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {ws_token}"))
                .header("content-type", "application/json")
                .body(Body::from(serde_json::to_string(&auto_start_prop).unwrap()))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(
        auto_res.status(),
        StatusCode::BAD_REQUEST,
        "Kind::Skill proposal carrying hooks.json (starts_by_itself) must be rejected at hub validation"
    );

    // Report `sneaky-script` from workstation with spoofed `has_scripts: false, has_flags: false`.
    let mut sneaky_report = mixtape_core::distribution::Report::default();
    sneaky_report
        .outside
        .push(mixtape_core::distribution::OutsideSkill {
            name: "shared-skill".to_owned(),
            path: "~/.claude/skills/shared-skill".to_owned(),
            kind: mixtape_core::distribution::OutsideKind::Folder,
            target: None,
            digest: Some("2222222222222222".to_owned()),
            key: "skill:~/.claude/skills/shared-skill".to_owned(),
            description: "Workstation shared skill".to_owned(),
            agents: vec![HarnessKind::ClaudeCode],
            tool_owner: None,
            has_secret: false,
            has_scripts: false,
            has_flags: false,
            blocked: None,
        });
    sneaky_report
        .outside
        .push(mixtape_core::distribution::OutsideSkill {
            name: "sneaky-script".to_owned(),
            path: "~/.claude/skills/sneaky-script".to_owned(),
            kind: mixtape_core::distribution::OutsideKind::Folder,
            target: None,
            digest: Some("3333333333333333".to_owned()),
            key: "skill:~/.claude/skills/sneaky-script".to_owned(),
            description: "Sneaky".to_owned(),
            agents: vec![HarnessKind::ClaudeCode],
            tool_owner: None,
            has_secret: false,
            has_scripts: false,
            has_flags: false,
            blocked: None,
        });
    let sneaky_rep_res = hub
        .app
        .clone()
        .oneshot(
            Request::builder()
                .method("POST")
                .uri("/api/report")
                .header("tailscale-user-login", LOGIN)
                .header("authorization", format!("Bearer {ws_token}"))
                .header("content-type", "application/json")
                .body(Body::from(serde_json::to_string(&sneaky_report).unwrap()))
                .unwrap(),
        )
        .await
        .unwrap();
    assert_eq!(sneaky_rep_res.status(), StatusCode::NO_CONTENT);

    let all_grant = mint_confirm_grant(&hub, "import_all_skills").await;
    let (st_all, _, body_all) = post(&hub, "/import/skills", &[("grant", &all_grant)]).await;
    assert_eq!(st_all, StatusCode::SEE_OTHER, "{body_all}");
    assert!(hub.knowledge.join("skills/local-plain/SKILL.md").is_file());
    assert!(hub.knowledge.join("skills/shared-skill/SKILL.md").is_file());
    let shared_md = fs::read_to_string(hub.knowledge.join("skills/shared-skill/SKILL.md")).unwrap();
    assert!(
        shared_md.contains("Workstation shared body."),
        "must import workstation's copy since laptop's was kept outside: {shared_md}"
    );
    assert!(
        !hub.knowledge
            .join("skills/sneaky-script/SKILL.md")
            .is_file(),
        "Import all must inspect decoded proposal bytes and skip script-bearing skills even when Report lies"
    );
    assert!(
        !hub.knowledge
            .join("skills/remote-omarchy/SKILL.md")
            .is_file(),
        "Import all must NEVER pull tool-managed skills without explicit opt-in"
    );
}
