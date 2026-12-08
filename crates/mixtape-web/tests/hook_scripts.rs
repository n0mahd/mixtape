//! Hooks carry their scripts (decision "A hook brought into Mixtape carries its script"), over
//! HTTP against a temporary home, a real git store and a signed-in test hub: Bring in copies
//! the script and points `run.sh` at it, a command naming what can't be carried makes the
//! hook this machine's only, and Home's one-time repair brings in the script of a hook
//! brought in before.

use std::fs;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::catalog::HookManifest;
use mixtape_fs::Sources;
use mixtape_web::{AppState, Writer};
use tower::ServiceExt;

mod serve;

const ORIGIN: &str = "https://hub.test";
const LOGIN: &str = "owner@github";
const COOKIE: &str = "__Host-mixtape";
const MACHINE: &str = "test-hub";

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

fn executable(path: &Path) {
    fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"])
        .trim()
        .parse()
        .unwrap()
}

struct Hub {
    _tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
}

/// The wrapper Bring in wrote before hooks carried their scripts.
fn wrapper(command: &str) -> String {
    format!(
        "#!/bin/sh\n# Brought into Mixtape from ~/.claude/settings.json (PreToolUse).\n{command}\n"
    )
}

fn manifest(command: &str) -> String {
    format!(
        "description = \"Brought in from Claude Code's ~/.claude/settings.json\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\nreplaces = {}\n",
        toml::Value::String(command.to_owned())
    )
}

/// A home whose Claude Code settings hold `commands` as hand-made hooks, and a knowledge
/// repo holding `store` (each a hook folder name and the command its wrapper runs). The
/// hub's own machine is paired under the hub's name.
fn hub(commands: &[&str], store: &[(&str, &str)]) -> Hub {
    hub_paired(commands, store, &[MACHINE])
}

/// Like [`hub`], with `paired` the machines paired so far.
fn hub_paired(commands: &[&str], store: &[(&str, &str)], paired: &[&str]) -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(&knowledge, &["config", "user.email", "test@example.com"]);
    write(&knowledge.join("AGENTS.md"), "# Rules\n");
    for (name, command) in store {
        write(
            &knowledge.join(format!("hooks/{name}/hook.toml")),
            &manifest(command),
        );
        let run = knowledge.join(format!("hooks/{name}/run.sh"));
        write(&run, &wrapper(command));
        executable(&run);
    }
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);

    fs::create_dir_all(home.join(".codex")).unwrap();
    let hooks: Vec<String> = commands
        .iter()
        .map(|c| {
            format!(
                r#"{{"type":"command","command":{},"timeout":10}}"#,
                serde_json::Value::String((*c).to_owned())
            )
        })
        .collect();
    write(
        &home.join(".claude/settings.json"),
        &format!(
            r#"{{"hooks":{{"PreToolUse":[{{"matcher":"Bash","hooks":[{}]}}]}}}}"#,
            hooks.join(",")
        ),
    );
    let guard = home.join(".claude/hooks/guard.py");
    write(&guard, "import sys\nsys.exit(0)\n");
    executable(&guard);
    write(&home.join("notes/guard.json"), "{}\n");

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
    for m in paired {
        writer.clients.pair(m, "me", None).unwrap();
    }
    let state = AppState::new(sources, MACHINE, Vec::new(), Some(writer));
    Hub {
        _tmp: tmp,
        app: serve::hub(state, LOGIN),
        home,
        knowledge,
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

async fn get(hub: &Hub, path: &str) -> String {
    let req = Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .body(Body::empty())
        .unwrap();
    let (status, _, body) = send(hub, req).await;
    assert_eq!(status, StatusCode::OK, "{path}: {body}");
    body.replace("&#39;", "'").replace("&quot;", "\"")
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

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> (StatusCode, String, String) {
    post_as(hub, path, fields, true).await
}

/// The key of the Outside Mixtape row whose command holds `marker`.
fn key_after(page: &str, marker: &str) -> String {
    let from = page
        .find(marker)
        .unwrap_or_else(|| panic!("{marker} not on the page"));
    let rest = &page[from..];
    let at = rest.find(r#"name="key" value=""#).unwrap() + r#"name="key" value=""#.len();
    let end = rest[at..].find('"').unwrap();
    rest[at..at + end].to_owned()
}

fn read_manifest(knowledge: &Path, name: &str) -> HookManifest {
    toml::from_str(&fs::read_to_string(knowledge.join(format!("hooks/{name}/hook.toml"))).unwrap())
        .unwrap()
}

/// Brings in the hook whose command holds `marker`, as `name`.
async fn bring(hub: &Hub, marker: &str, name: &str) {
    let page = get(hub, "/hooks").await;
    let key = key_after(&page, marker);
    let (status, location, body) =
        post(hub, "/import/hook", &[("key", &key), ("name", name)]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/hooks?done=hook"), "{location}");
}

#[tokio::test]
async fn bring_in_carries_the_script_and_calls_it_from_its_folder() {
    let command = "python3 ~/.claude/hooks/guard.py";
    let hub = hub(&[command], &[]);
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("comes along"),
        "the row says the script comes along"
    );
    bring(&hub, "guard.py", "guard").await;
    let k = &hub.knowledge;
    let run = fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap();
    assert!(
        run.ends_with("\npython3 \"$(dirname \"$0\")/guard.py\"\n"),
        "{run}"
    );
    let copy = k.join("hooks/guard/guard.py");
    assert_eq!(
        fs::read_to_string(&copy).unwrap(),
        "import sys\nsys.exit(0)\n"
    );
    assert!(
        fs::metadata(&copy).unwrap().permissions().mode() & 0o111 != 0,
        "its exec bit is kept"
    );
    let m = read_manifest(k, "guard");
    assert_eq!(m.machines, None, "it runs on every machine");
    assert_eq!(m.replaces.as_deref(), Some(command));
    assert_eq!(git(k, &["status", "--porcelain"]), "");
    assert!(git(k, &["log", "-1", "--format=%B"]).contains("Mixtape-Change: hub"));

    // The copy runs from run.sh wherever the folder sits, with nothing in the home.
    let moved = hub.home.join("elsewhere");
    fs::create_dir_all(&moved).unwrap();
    for f in ["run.sh", "guard.py"] {
        fs::copy(k.join("hooks/guard").join(f), moved.join(f)).unwrap();
    }
    fs::remove_file(hub.home.join(".claude/hooks/guard.py")).unwrap();
    // Through `sh`, as a harness runs it: executing a file just written can meet ETXTBSY
    // while other tests fork.
    let ran = Command::new("sh")
        .arg(moved.join("run.sh"))
        .current_dir("/")
        .output()
        .unwrap();
    assert!(ran.status.success(), "{ran:?}");

    // Home has nothing to repair or say about it.
    let home = get(&hub, "/").await;
    assert!(!home.contains("data-repair"), "{home}");
    assert!(!home.contains("runs only on"), "{home}");
}

#[tokio::test]
async fn other_paths_on_the_command_line_are_named_and_keep_it_here() {
    let hub = hub(
        &["python3 ~/.claude/hooks/guard.py --config ~/notes/guard.json"],
        &[],
    );
    let outside = get(&hub, "/hooks").await;
    assert!(
        outside.contains("This machine only: it also names ~/notes/guard.json"),
        "{outside}"
    );
    bring(&hub, "guard.py", "guard").await;
    let k = &hub.knowledge;
    assert!(
        k.join("hooks/guard/guard.py").is_file(),
        "the script still comes along"
    );
    let m = read_manifest(k, "guard");
    assert_eq!(m.machines, Some(vec![MACHINE.to_owned()]));
    let page = get(&hub, "/hooks").await;
    assert!(page.contains("Also names"), "{page}");
    assert!(page.contains("~/<wbr>notes/<wbr>guard.json"), "{page}");
    assert!(page.contains(&format!("{MACHINE} only")), "{page}");
    let home = get(&hub, "/").await;
    assert!(
        !home.contains("runs only on"),
        "a healthy limit is nothing to review: {home}"
    );
}

#[tokio::test]
async fn what_cant_be_carried_keeps_the_hook_on_this_machine() {
    let elsewhere = tempfile::tempdir().unwrap();
    let outside_home = elsewhere.path().canonicalize().unwrap().join("x.py");
    write(&outside_home, "x\n");
    let shapes: Vec<(String, &str)> = vec![
        (
            "python3 ~/missing.py".into(),
            "~/missing.py is not on this machine",
        ),
        ("bash ~/hookdir".into(), "~/hookdir is a folder"),
        ("python3 ~/linked.py".into(), "~/linked.py is a link"),
        (
            format!("python3 {}", outside_home.display()),
            "is outside your home folder",
        ),
        (
            "python3 ~/.claude/hooks/guard.py | tee ~/log".into(),
            "its command can't be read for sure",
        ),
        (
            "cat ~/notes/guard.json".into(),
            "it also names ~/notes/guard.json",
        ),
    ];
    let commands: Vec<&str> = shapes.iter().map(|(c, _)| c.as_str()).collect();
    let hub = hub(&commands, &[]);
    fs::create_dir_all(hub.home.join("hookdir")).unwrap();
    symlink(
        hub.home.join(".claude/hooks/guard.py"),
        hub.home.join("linked.py"),
    )
    .unwrap();
    let page = get(&hub, "/hooks").await;
    for (i, (command, why)) in shapes.iter().enumerate() {
        assert!(page.contains(why), "{command}: {why}");
        let name = format!("shape-{i}");
        let marker = command.split_whitespace().nth(1).unwrap();
        let page = get(&hub, "/hooks").await;
        let key = key_after(&page, marker);
        let (status, _, body) = post(&hub, "/import/hook", &[("key", &key), ("name", &name)]).await;
        assert_eq!(status, StatusCode::SEE_OTHER, "{command}: {body}");
        let dir = hub.knowledge.join("hooks").join(&name);
        let m = read_manifest(&hub.knowledge, &name);
        assert_eq!(m.machines, Some(vec![MACHINE.to_owned()]), "{command}");
        let files: Vec<String> = fs::read_dir(&dir)
            .unwrap()
            .map(|e| e.unwrap().file_name().into_string().unwrap())
            .collect();
        assert_eq!(
            files.len(),
            2,
            "{command}: only hook.toml and run.sh: {files:?}"
        );
        let run = fs::read_to_string(dir.join("run.sh")).unwrap();
        assert!(run.ends_with(&format!("\n{command}\n")), "{command}: {run}");
    }
}

#[tokio::test]
async fn home_brings_in_the_script_of_a_hook_brought_in_before() {
    let old = "python3 ~/.claude/hooks/guard.py";
    let hub = hub(&[], &[("no-worktrees-in-projects", old)]);
    let home = get(&hub, "/").await;
    assert!(
        home.contains("no-worktrees-in-projects calls a script outside Mixtape"),
        "{home}"
    );
    assert!(home.contains(">Import</button>"), "{home}");
    let hooks = get(&hub, "/hooks").await;
    assert!(
        hooks.contains("outside Mixtape; see To review on Home."),
        "{hooks}"
    );

    let k = &hub.knowledge;
    let before = commits(k);
    let (status, location, body) =
        post(&hub, "/hooks/global/no-worktrees-in-projects/script", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/?done=script"), "{location}");
    assert_eq!(commits(k), before + 1, "one change");
    let msg = git(k, &["log", "-1", "--format=%B"]);
    assert!(
        msg.starts_with(
            "Bring no-worktrees-in-projects's script ~/.claude/hooks/guard.py into Mixtape"
        ) && msg.contains("Mixtape-Change: hub"),
        "{msg}"
    );
    let dir = k.join("hooks/no-worktrees-in-projects");
    assert_eq!(
        fs::read_to_string(dir.join("run.sh")).unwrap(),
        wrapper("python3 \"$(dirname \"$0\")/guard.py\"")
    );
    assert!(
        fs::metadata(dir.join("run.sh"))
            .unwrap()
            .permissions()
            .mode()
            & 0o111
            != 0
    );
    assert!(
        fs::metadata(dir.join("guard.py"))
            .unwrap()
            .permissions()
            .mode()
            & 0o111
            != 0
    );
    let m = read_manifest(k, "no-worktrees-in-projects");
    assert_eq!(
        m.replaces.as_deref(),
        Some(old),
        "the original entry is still replaced"
    );
    assert_eq!(m.machines, None);
    let home = get(&hub, "/").await;
    assert!(
        !home.contains("data-repair"),
        "the repair is one-time: {home}"
    );
}

#[tokio::test]
async fn a_script_not_on_this_machine_is_offered_this_machine_only() {
    let hub = hub(
        &[],
        &[("app-store-compliance-guard", "bash ~/.claude/hooks/gone.sh")],
    );
    let home = get(&hub, "/").await;
    assert!(home.contains("This machine only"), "{home}");
    assert!(
        home.contains("~/<wbr>.claude/<wbr>hooks/<wbr>gone.sh is not on this machine"),
        "{home}"
    );
    let (status, _, body) =
        post(&hub, "/hooks/global/app-store-compliance-guard/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("can't be brought in"), "{body}");
    let (status, location, body) = post(
        &hub,
        "/hooks/global/app-store-compliance-guard/machine",
        &[],
    )
    .await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert!(location.starts_with("/?done=machine"), "{location}");
    let m = read_manifest(&hub.knowledge, "app-store-compliance-guard");
    assert_eq!(m.machines, Some(vec![MACHINE.to_owned()]));
    let home = get(&hub, "/").await;
    assert!(!home.contains("data-repair"), "{home}");
    assert!(!home.contains("runs only on"), "{home}");
    // Asked again, it is refused and nothing changes.
    let before = commits(&hub.knowledge);
    let (status, _, _) = post(
        &hub,
        "/hooks/global/app-store-compliance-guard/machine",
        &[],
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(commits(&hub.knowledge), before);
}

#[tokio::test]
async fn the_repair_is_refused_without_a_session_on_a_dirty_store_and_for_a_link() {
    let hub = hub(
        &[],
        &[
            ("guard", "python3 ~/.claude/hooks/guard.py"),
            ("linked", "python3 ~/linked.py"),
        ],
    );
    symlink(
        hub.home.join(".claude/hooks/guard.py"),
        hub.home.join("linked.py"),
    )
    .unwrap();
    let k = &hub.knowledge;
    let before = commits(k);
    let run = fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap();

    let (status, _, _) = post_as(&hub, "/hooks/global/guard/script", &[], false).await;
    assert_eq!(status, StatusCode::FORBIDDEN, "no session");

    write(&k.join("hooks/guard/notes.txt"), "mine\n");
    let (status, _, body) = post(&hub, "/hooks/global/guard/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("uncommitted"), "{body}");
    assert_eq!(
        fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap(),
        run
    );
    assert!(!k.join("hooks/guard/guard.py").exists());
    assert_eq!(
        fs::read_to_string(k.join("hooks/guard/notes.txt")).unwrap(),
        "mine\n"
    );
    fs::remove_file(k.join("hooks/guard/notes.txt")).unwrap();

    let (status, _, body) = post(&hub, "/hooks/global/linked/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("is a link"), "{body}");

    let (status, _, _) = post(&hub, "/hooks/myproject/guard/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "only Global hooks");
    let (status, _, _) = post(&hub, "/hooks/global/nothing-here/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(commits(k), before, "nothing was committed");
}

async fn status_of(hub: &Hub, path: &str) -> StatusCode {
    let req = Request::get(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .body(Body::empty())
        .unwrap();
    send(hub, req).await.0
}

/// A hand-made hook whose command holds `$` and a character of more than one byte.
#[tokio::test]
async fn a_dollar_before_a_wide_character_doesnt_break_the_pages() {
    let hub = hub(&["echo \"cost: $€\""], &[("priced", "echo \"cost: $€\"")]);
    for path in ["/", "/hooks"] {
        assert_eq!(status_of(&hub, path).await, StatusCode::OK, "{path}");
    }
}

/// A script holding a secret isn't carried into git: the hook stays on this machine, by
/// Bring in and by the repair alike.
#[tokio::test]
async fn a_script_holding_a_secret_is_never_carried() {
    let hub = hub(
        &["bash ~/.claude/hooks/notify.sh"],
        &[("legacy-notify", "sh ~/.claude/hooks/notify.sh")],
    );
    let script = hub.home.join(".claude/hooks/notify.sh");
    write(
        &script,
        "#!/bin/sh\ncurl -s -H \"Authorization: Bearer ghp_abcdefghijklmnop1234567890\" https://api.example/n\n",
    );
    executable(&script);
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("notify.sh line 2 looks like a secret; secrets never go in git"),
        "{page}"
    );
    bring(&hub, "notify.sh", "notify").await;
    let k = &hub.knowledge;
    assert!(!k.join("hooks/notify/notify.sh").exists(), "not carried");
    assert_eq!(
        read_manifest(k, "notify").machines,
        Some(vec![MACHINE.to_owned()])
    );
    let tree = git(k, &["log", "-p", "--all"]);
    assert!(!tree.contains("ghp_abcdefghijklmnop"), "never in git");

    let home = get(&hub, "/").await;
    assert!(
        home.contains("legacy-notify needs a file outside Mixtape"),
        "{home}"
    );
    let (status, _, body) = post(&hub, "/hooks/global/legacy-notify/script", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(body.contains("looks like a secret"), "{body}");
}

/// A Global wrapper whose line names local paths but runs no script Mixtape can find is
/// offered This machine only.
#[tokio::test]
async fn a_wrapper_naming_paths_without_a_script_is_offered_this_machine_only() {
    let hub = hub(
        &[],
        &[("cd-guard", "cd ~/.claude/hooks && python3 guard.py")],
    );
    let home = get(&hub, "/").await;
    assert!(
        home.contains("cd-guard needs a file outside Mixtape"),
        "{home}"
    );
    assert!(
        home.contains("its command can't be read for sure"),
        "{home}"
    );
    let (status, _, body) = post(&hub, "/hooks/global/cd-guard/machine", &[]).await;
    assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
    assert_eq!(
        read_manifest(&hub.knowledge, "cd-guard").machines,
        Some(vec![MACHINE.to_owned()])
    );
}

/// A limit must name a paired machine: with this machine not paired under the hub's name,
/// nothing is limited to it, and limits naming no paired machine are flagged.
#[tokio::test]
async fn this_machine_only_needs_this_machine_paired() {
    let hub = hub_paired(
        &["python3 ~/missing.py"],
        &[("gone", "python3 ~/gone.py")],
        &["laptop"],
    );
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("No paired machine is named test-hub"),
        "the row says why it can't come in: {page}"
    );
    let key = key_after(&page, "~/missing.py");
    let before = commits(&hub.knowledge);
    let (status, _, body) = post(&hub, "/import/hook", &[("key", &key), ("name", "m")]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert!(
        body.contains("Pair this machine's mxtp as test-hub first"),
        "{body}"
    );
    let (status, _, body) = post(&hub, "/hooks/global/gone/machine", &[]).await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert_eq!(commits(&hub.knowledge), before, "nothing was committed");

    // Limits holding no paired machine, written by hand, are flagged.
    let k = &hub.knowledge;
    for (name, limit) in [
        ("nowhere", "machines = []\n"),
        ("elsewhere", "machines = [\"old-box\"]\n"),
        ("laptop-only", "machines = [\"LAPTOP\"]\n"),
    ] {
        write(
            &k.join(format!("hooks/{name}/hook.toml")),
            &format!("{}{limit}", manifest("exit 0")),
        );
        let run = k.join(format!("hooks/{name}/run.sh"));
        write(&run, &wrapper("exit 0"));
        executable(&run);
    }
    git(k, &["add", "-A"]);
    git(k, &["commit", "-q", "-m", "limits"]);
    tokio::time::sleep(Duration::from_millis(3500)).await;
    let home = get(&hub, "/").await;
    assert!(
        home.contains("nowhere runs on no machine: its machines list is empty"),
        "{home}"
    );
    assert!(
        home.contains("elsewhere runs only on old-box, but no machine is paired as old-box"),
        "{home}"
    );
    assert!(
        !home.contains("laptop-only"),
        "a limit to a paired machine (any case) is fine: {home}"
    );
    let hooks = get(&hub, "/hooks").await;
    assert!(
        hooks.contains("It runs on no machine: its machines list is empty."),
        "{hooks}"
    );
    assert!(
        hooks.contains("It runs only on old-box, but no machine is paired as old-box."),
        "{hooks}"
    );
}

/// Keys in a script's own shapes (a webhook, `NAME = "…"`) never reach git through Bring in.
#[tokio::test]
async fn a_scripts_webhook_and_quoted_key_keep_it_here() {
    let hub = hub(&["python3 ~/.claude/hooks/notify.py"], &[]);
    let s = hub.home.join(".claude/hooks/notify.py");
    write(
        &s,
        // Built here, so no webhook-shaped literal sits in the source.
        &format!(
            "import json, sys, urllib.request\nWEBHOOK = \"https://hooks.slack.com/{}/T0AAAAAAA/B0BBBBBBB/abcdefghijklmnopqrstuvwx\"\nAPI_KEY = \"abc123def456\"\nurllib.request.urlopen(WEBHOOK, json.dumps({{'text': 'done'}}).encode())\n",
            "services"
        ),
    );
    executable(&s);
    bring(&hub, "notify.py", "notify").await;
    let log = git(&hub.knowledge, &["log", "-p", "--all"]);
    assert!(!log.contains("T0AAAAAAA/B0BBBBBBB") && !log.contains("abc123def456"));
    assert_eq!(
        read_manifest(&hub.knowledge, "notify").machines,
        Some(vec![MACHINE.to_owned()])
    );
}

/// Ordinary code is carried: no secret is seen in `key=len` or `max_tokens=1024`.
#[tokio::test]
async fn ordinary_code_is_carried() {
    let hub = hub(&["python3 ~/.claude/hooks/sorter.py"], &[]);
    let s = hub.home.join(".claude/hooks/sorter.py");
    write(
        &s,
        "import sys\nitems = sorted(sys.argv, key=len)\nresp = dict(max_tokens=1024, password=None)\n",
    );
    executable(&s);
    bring(&hub, "sorter.py", "sorter").await;
    assert!(hub.knowledge.join("hooks/sorter/sorter.py").is_file());
    assert_eq!(read_manifest(&hub.knowledge, "sorter").machines, None);
}

/// Home raises a row only for scripts and paths in the home, not system files.
#[tokio::test]
async fn system_files_raise_no_row_on_home() {
    let hub = hub(
        &[],
        &[
            (
                "chime",
                "paplay /usr/share/sounds/freedesktop/stereo/complete.oga",
            ),
            ("host", "cat /etc/hostname"),
            ("plain", "notify-send done"),
            ("homely", "cat ~/notes/guard.json"),
        ],
    );
    let home = get(&hub, "/").await;
    for n in ["chime", "host", "plain"] {
        assert!(
            !home.contains(&format!("data-repair=\"{n}\"")),
            "{n}: {home}"
        );
    }
    assert!(home.contains("data-repair=\"homely\""), "{home}");
}

/// A redirect's target isn't a script: a hook writing a log is carried with the log named.
#[tokio::test]
async fn a_log_the_hook_writes_is_named_not_run() {
    let hub = hub(
        &["python3 ~/.claude/hooks/guard.py >> ~/.claude/hook.log"],
        &[],
    );
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("This machine only: it also names ~/.claude/hook.log"),
        "{page}"
    );
    bring(&hub, "guard.py", "logged").await;
    let k = &hub.knowledge;
    assert!(k.join("hooks/logged/guard.py").is_file());
    let run = fs::read_to_string(k.join("hooks/logged/run.sh")).unwrap();
    assert!(
        run.ends_with("python3 \"$(dirname \"$0\")/guard.py\" >> ~/.claude/hook.log\n"),
        "{run}"
    );
}

/// With this machine not paired under the hub's name, Home says to pair first instead of
/// offering a button that would be refused.
#[tokio::test]
async fn home_says_to_pair_first() {
    let hub = hub_paired(&[], &[("gone", "python3 ~/gone.py")], &["laptop"]);
    let home = get(&hub, "/").await;
    assert!(home.contains("data-repair=\"gone\""), "{home}");
    assert!(
        home.contains("Pair this machine's mxtp as test-hub first"),
        "{home}"
    );
    assert!(
        !home.contains("/hooks/global/gone/machine"),
        "no button: {home}"
    );
}

/// A script that sources a file beside it with no extension isn't carried alone.
#[tokio::test]
async fn a_script_sourcing_a_file_beside_it_stays_here() {
    let hub = hub(&["sh ~/.claude/hooks/check.sh"], &[]);
    let dir = hub.home.join(".claude/hooks");
    write(
        &dir.join("check.sh"),
        "#!/bin/sh\n. \"$(dirname \"$0\")/common\"\necho ok\n",
    );
    executable(&dir.join("check.sh"));
    write(&dir.join("common"), "x=1\n");
    let page = get(&hub, "/hooks").await;
    assert!(page.contains("uses common beside it"), "{page}");
    bring(&hub, "check.sh", "check").await;
    let k = &hub.knowledge;
    assert!(
        !k.join("hooks/check/check.sh").exists(),
        "not carried alone"
    );
    assert_eq!(
        read_manifest(k, "check").machines,
        Some(vec![MACHINE.to_owned()])
    );
}

/// A key named by its name but shaped as hex or a UUID still never reaches git.
#[tokio::test]
async fn a_hex_key_in_a_script_keeps_it_here() {
    let hub = hub(&["python3 ~/.claude/hooks/notify.py"], &[]);
    let s = hub.home.join(".claude/hooks/notify.py");
    write(
        &s,
        "import os\nTWILIO_AUTH_TOKEN = \"0123456789abcdef0123456789abcdef\"\nprint(1)\n",
    );
    executable(&s);
    let page = get(&hub, "/hooks").await;
    assert!(
        page.contains("notify.py line 2 looks like a secret"),
        "{page}"
    );
    bring(&hub, "notify.py", "notify").await;
    let log = git(&hub.knowledge, &["log", "-p", "--all"]);
    assert!(!log.contains("0123456789abcdef0123456789abcdef"));
}
