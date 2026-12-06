//! A skill's other files over HTTP: editing, adding, renaming and deleting them, with real
//! temporary git repos and a signed-in hub. Every refusal must leave the repos as they were.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::kernel::Slug;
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
    String::from_utf8_lossy(&out.stdout).trim().to_owned()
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
    git(dir, &["config", "commit.gpgsign", "false"]);
    for (rel, text) in files {
        write(&dir.join(rel), text);
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"]).parse().unwrap()
}

fn mode(p: &Path) -> u32 {
    fs::metadata(p).unwrap().permissions().mode() & 0o777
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

const PDF: &str = "---\nname: pdf\ndescription: Reads PDFs\n---\n# PDF\n";

fn hub() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().to_path_buf();
    let knowledge = home.join("Knowledge");
    repo(
        &knowledge,
        &[
            ("AGENTS.md", "# Rules\n"),
            ("skills/pdf/SKILL.md", PDF),
            ("skills/pdf/scripts/run.sh", "echo hi\n"),
            ("skills/pdf/references/notes.md", "# Notes\n"),
            ("skills/pdf/blob.dat", "placeholder"),
        ],
    );
    let run = knowledge.join("skills/pdf/scripts/run.sh");
    fs::set_permissions(&run, fs::Permissions::from_mode(0o755)).unwrap();
    fs::write(
        knowledge.join("skills/pdf/blob.dat"),
        [0xff, 0xfe, 0x00, 0x01],
    )
    .unwrap();
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "exec and blob"]);
    let shop = home.join("Projects/shop");
    repo(
        &shop,
        &[
            (
                ".agents/skills/stock/SKILL.md",
                "---\ndescription: Count stock\n---\n",
            ),
            (".agents/skills/stock/notes.md", "Count\n"),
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
    let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
    let app = serve::hub(state, LOGIN);
    Hub {
        _tmp: tmp,
        home,
        knowledge,
        shop,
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

async fn get_as(hub: &Hub, path: &str, signed_in: bool) -> Got {
    let mut req = Request::get(path).header("tailscale-user-login", LOGIN);
    if signed_in {
        req = req.header(header::COOKIE, format!("{COOKIE}={}", hub.cookie));
    }
    send(hub, req.body(Body::empty()).unwrap()).await
}

async fn get(hub: &Hub, path: &str) -> Got {
    get_as(hub, path, true).await
}

#[derive(Clone, Copy)]
struct As {
    signed_in: bool,
    good_csrf: bool,
    json: bool,
}

const OWNER: As = As {
    signed_in: true,
    good_csrf: true,
    json: false,
};

async fn post_as(hub: &Hub, path: &str, fields: &[(&str, &str)], who: As) -> Got {
    let csrf = if who.good_csrf {
        hub.csrf.as_str()
    } else {
        "wrong"
    };
    let mut body: Vec<String> = vec![format!("csrf={}", enc(csrf))];
    body.extend(fields.iter().map(|(k, v)| format!("{k}={}", enc(v))));
    let mut req = Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
    if who.signed_in {
        req = req.header(header::COOKIE, format!("{COOKIE}={}", hub.cookie));
    }
    if who.json {
        req = req.header(header::ACCEPT, "application/json");
    }
    send(hub, req.body(Body::from(body.join("&"))).unwrap()).await
}

async fn post(hub: &Hub, path: &str, fields: &[(&str, &str)]) -> Got {
    post_as(hub, path, fields, OWNER).await
}

/// The hidden `base` field of an editor page.
fn base_of(page: &str) -> String {
    let at = page.find("name=\"base\" value=\"").unwrap() + "name=\"base\" value=\"".len();
    page[at..].split('"').next().unwrap().to_owned()
}

fn status_clean(dir: &Path) {
    assert_eq!(git(dir, &["status", "--porcelain"]), "", "repo is clean");
}

#[tokio::test]
async fn editing_a_file_is_one_commit_and_keeps_the_execute_bit() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let page = get(&hub, "/skills/private/pdf/edit/scripts/run.sh").await;
    assert_eq!(page.status, StatusCode::OK, "{}", page.body);
    assert!(page.body.contains("echo hi"));
    assert!(
        page.body
            .contains("~/<wbr>Knowledge/<wbr>skills/<wbr>pdf/<wbr>scripts/<wbr>run.sh"),
        "{}",
        page.body
    );
    assert!(page.body.contains("A script"), "{}", page.body);
    let base = base_of(&page.body);

    let saved = post(
        &hub,
        "/skills/private/pdf/edit/scripts/run.sh",
        &[("base", &base), ("text", "echo bye\r\n")],
    )
    .await;
    assert_eq!(saved.status, StatusCode::SEE_OTHER, "{}", saved.body);
    assert!(
        saved.location.starts_with("/skills/private/pdf?saved="),
        "{}",
        saved.location
    );
    let run = hub.knowledge.join("skills/pdf/scripts/run.sh");
    assert_eq!(fs::read_to_string(&run).unwrap(), "echo bye\n");
    assert_eq!(mode(&run), 0o755, "still executable");
    assert_eq!(commits(&hub.knowledge), before + 1);
    status_clean(&hub.knowledge);
    let head = git(
        &hub.knowledge,
        &["show", "--name-only", "--format=%B", "HEAD"],
    );
    assert!(
        head.starts_with("Edit pdf/scripts/run.sh in Mixtape"),
        "{head}"
    );
    assert!(head.contains("Mixtape-Change: hub"), "{head}");
    assert!(
        head.trim_end().ends_with("skills/pdf/scripts/run.sh"),
        "{head}"
    );
    assert_eq!(
        git(
            &hub.knowledge,
            &["ls-files", "-s", "skills/pdf/scripts/run.sh"]
        )
        .split(' ')
        .next(),
        Some("100755")
    );

    // The same text commits nothing.
    let page = get(&hub, "/skills/private/pdf/edit/scripts/run.sh").await;
    let base = base_of(&page.body);
    let same = post(
        &hub,
        "/skills/private/pdf/edit/scripts/run.sh",
        &[("base", &base), ("text", "echo bye\n")],
    )
    .await;
    assert!(same.location.contains("unchanged=1"), "{}", same.location);
    assert_eq!(commits(&hub.knowledge), before + 1);

    // SKILL.md keeps its own editor.
    let skill_md = get(&hub, "/skills/private/pdf/edit/SKILL.md").await;
    assert_eq!(skill_md.status, StatusCode::SEE_OTHER);
    assert_eq!(skill_md.location, "/skills/private/pdf/edit");
}

#[tokio::test]
async fn a_changed_or_dirty_file_is_not_overwritten() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let page = get(&hub, "/skills/private/pdf/edit/references/notes.md").await;
    let base = base_of(&page.body);
    // Someone commits a change after the editor opened.
    let notes = hub.knowledge.join("skills/pdf/references/notes.md");
    fs::write(&notes, "# Notes, theirs\n").unwrap();
    git(&hub.knowledge, &["commit", "-q", "-am", "theirs"]);
    let got = post(
        &hub,
        "/skills/private/pdf/edit/references/notes.md",
        &[("base", &base), ("text", "# Mine\n")],
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(
        got.body.contains("changed since you opened it"),
        "{}",
        got.body
    );
    assert!(got.body.contains("# Mine"), "the owner's text is kept");
    assert_eq!(fs::read_to_string(&notes).unwrap(), "# Notes, theirs\n");
    assert_eq!(commits(&hub.knowledge), before + 1);

    // An uncommitted hand edit.
    fs::write(&notes, "# By hand\n").unwrap();
    let page = get(&hub, "/skills/private/pdf/edit/references/notes.md").await;
    let got = post_as(
        &hub,
        "/skills/private/pdf/edit/references/notes.md",
        &[("base", &base_of(&page.body)), ("text", "# Mine\n")],
        As {
            json: true,
            ..OWNER
        },
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(got.body.starts_with("{\"error\":"), "{}", got.body);
    assert!(got.body.contains("uncommitted"), "{}", got.body);
    assert_eq!(fs::read_to_string(&notes).unwrap(), "# By hand\n");
}

#[tokio::test]
async fn adding_asks_first_and_the_new_file_is_not_executable() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let page = get(&hub, "/skills/private/pdf/add").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(page.body.contains("name=\"path\""));
    let fields = [
        ("op", "add"),
        ("path", "bin/tool.sh"),
        ("text", "echo tool"),
    ];
    let ask = post(&hub, "/skills/private/pdf/files", &fields).await;
    assert_eq!(ask.status, StatusCode::OK, "{}", ask.body);
    assert!(
        ask.body.contains("Add ~/Knowledge/skills/pdf/bin/tool.sh"),
        "{}",
        ask.body
    );
    assert!(ask.body.contains("not executable"));
    assert!(ask.body.contains("name=\"confirmed\" value=\"1\""));
    assert!(
        !hub.knowledge.join("skills/pdf/bin").exists(),
        "asking wrote nothing"
    );
    assert_eq!(commits(&hub.knowledge), before);

    let mut confirmed = fields.to_vec();
    confirmed.push(("confirmed", "1"));
    let done = post(&hub, "/skills/private/pdf/files", &confirmed).await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    let tool = hub.knowledge.join("skills/pdf/bin/tool.sh");
    assert_eq!(fs::read_to_string(&tool).unwrap(), "echo tool\n");
    assert_eq!(mode(&tool) & 0o111, 0);
    assert_eq!(commits(&hub.knowledge), before + 1);
    status_clean(&hub.knowledge);
    assert!(
        git(&hub.knowledge, &["log", "-1", "--format=%s"])
            .starts_with("Add pdf/bin/tool.sh in Mixtape")
    );

    // Something is already there.
    let again = post(&hub, "/skills/private/pdf/files", &confirmed).await;
    assert_eq!(again.status, StatusCode::CONFLICT);
    assert!(again.body.contains("already exists"), "{}", again.body);
    assert_eq!(commits(&hub.knowledge), before + 1);
}

#[tokio::test]
async fn renaming_keeps_the_execute_bit_and_the_scripts_note() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let page = get(&hub, "/skills/private/pdf/rename/scripts/run.sh").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(
        page.body.contains("name=\"to\" value=\"scripts/run.sh\""),
        "{}",
        page.body
    );
    let ask = post(
        &hub,
        "/skills/private/pdf/files",
        &[("op", "rename"), ("path", "scripts/run.sh"), ("to", "tool")],
    )
    .await;
    assert_eq!(ask.status, StatusCode::OK, "{}", ask.body);
    assert!(ask.body.contains("It stays executable."), "{}", ask.body);
    let done = post(
        &hub,
        "/skills/private/pdf/files",
        &[
            ("op", "rename"),
            ("path", "scripts/run.sh"),
            ("to", "tool"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    let tool = hub.knowledge.join("skills/pdf/tool");
    assert_eq!(mode(&tool), 0o755);
    assert!(!hub.knowledge.join("skills/pdf/scripts").exists());
    assert_eq!(commits(&hub.knowledge), before + 1);
    status_clean(&hub.knowledge);
    let changed = git(
        &hub.knowledge,
        &["show", "--name-status", "--format=%s", "HEAD"],
    );
    assert!(
        changed.starts_with("Rename pdf/scripts/run.sh to tool in Mixtape"),
        "{changed}"
    );
    // The page still says it has scripts, by its execute bit (the name says nothing).
    let skill = get(&hub, "/skills/private/pdf").await;
    assert!(
        skill.body.contains("It has scripts (tool)"),
        "{}",
        skill.body
    );
}

#[tokio::test]
async fn renaming_onto_a_file_or_skill_md_is_refused() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    for (from, to, why) in [
        ("scripts/run.sh", "references/notes.md", "already exists"),
        (
            "scripts/run.sh",
            "SKILL.md",
            "SKILL.md can&#39;t be renamed",
        ),
        ("SKILL.md", "README.md", "SKILL.md can&#39;t be renamed"),
    ] {
        let got = post(
            &hub,
            "/skills/private/pdf/files",
            &[
                ("op", "rename"),
                ("path", from),
                ("to", to),
                ("confirmed", "1"),
            ],
        )
        .await;
        assert_eq!(got.status, StatusCode::CONFLICT, "{from} → {to}");
        assert!(got.body.contains(why), "{from} → {to}: {}", got.body);
    }
    assert_eq!(
        fs::read_to_string(hub.knowledge.join("skills/pdf/references/notes.md")).unwrap(),
        "# Notes\n"
    );
    assert_eq!(commits(&hub.knowledge), before);
    status_clean(&hub.knowledge);
}

#[tokio::test]
async fn deleting_asks_first_and_never_takes_skill_md() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let ask = get(&hub, "/skills/private/pdf/delete/references/notes.md").await;
    assert_eq!(ask.status, StatusCode::OK);
    assert!(
        ask.body
            .contains("Delete ~/Knowledge/skills/pdf/references/notes.md"),
        "{}",
        ask.body
    );
    assert!(ask.body.contains("git can undo"));
    let done = post(
        &hub,
        "/skills/private/pdf/files",
        &[
            ("op", "delete"),
            ("path", "references/notes.md"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert!(!hub.knowledge.join("skills/pdf/references").exists());
    assert_eq!(commits(&hub.knowledge), before + 1);
    status_clean(&hub.knowledge);

    // SKILL.md: the page says no and offers no button; a post is refused.
    let page = get(&hub, "/skills/private/pdf/delete/SKILL.md").await;
    assert!(
        page.body
            .contains("SKILL.md can&#39;t be renamed or deleted"),
        "{}",
        page.body
    );
    assert!(!page.body.contains("name=\"confirmed\""));
    let got = post_as(
        &hub,
        "/skills/private/pdf/files",
        &[("op", "delete"), ("path", "SKILL.md"), ("confirmed", "1")],
        As {
            json: true,
            ..OWNER
        },
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(
        got.body.contains("SKILL.md can't be renamed or deleted"),
        "{}",
        got.body
    );
    assert!(hub.knowledge.join("skills/pdf/SKILL.md").exists());
    assert_eq!(commits(&hub.knowledge), before + 1);
}

#[tokio::test]
async fn paths_out_of_the_skill_are_refused() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let agents = hub.knowledge.join("AGENTS.md");
    // In the URL: plain and percent-encoded dots.
    for url in [
        "/skills/private/pdf/edit/../../AGENTS.md",
        "/skills/private/pdf/edit/%2e%2e/%2e%2e/AGENTS.md",
        "/skills/private/pdf/edit/%2E%2E%2F%2E%2E%2FAGENTS.md",
        "/skills/private/pdf/edit//etc/passwd",
        "/skills/private/pdf/rename/%2e%2e/%2e%2e/AGENTS.md",
        "/skills/private/pdf/delete/%2e%2e/%2e%2e/AGENTS.md",
    ] {
        let got = get(&hub, url).await;
        assert_ne!(got.status, StatusCode::OK, "{url}: {}", got.body);
        assert!(!got.body.contains("# Rules"), "{url} showed the file");
        assert!(
            !got.body.contains("name=\"confirmed\""),
            "{url} offered the change"
        );
    }
    let saved = post(
        &hub,
        "/skills/private/pdf/edit/%2e%2e/%2e%2e/AGENTS.md",
        &[("base", "x"), ("text", "pwned\n")],
    )
    .await;
    assert_ne!(saved.status, StatusCode::SEE_OTHER, "{}", saved.body);
    // In the form.
    for (op, path, to) in [
        ("add", "../../AGENTS.md", ""),
        ("add", "../escape.md", ""),
        ("add", "/tmp/abs.md", ""),
        ("add", ".git/config", ""),
        ("add", "a/./b.md", ""),
        ("rename", "references/notes.md", "../../AGENTS.md"),
        ("rename", "references/notes.md", "/tmp/abs.md"),
        ("delete", "../../AGENTS.md", ""),
    ] {
        let got = post(
            &hub,
            "/skills/private/pdf/files",
            &[
                ("op", op),
                ("path", path),
                ("to", to),
                ("text", "pwned"),
                ("confirmed", "1"),
            ],
        )
        .await;
        assert_eq!(
            got.status,
            StatusCode::CONFLICT,
            "{op} {path} {to}: {}",
            got.body
        );
        assert!(
            got.body.contains("isn&#39;t an allowed path"),
            "{op} {path} {to}: {}",
            got.body
        );
    }
    assert_eq!(fs::read_to_string(&agents).unwrap(), "# Rules\n");
    assert!(!hub.knowledge.join("skills/escape.md").exists());
    assert!(!Path::new("/tmp/abs.md").exists());
    assert_eq!(commits(&hub.knowledge), before);
    status_clean(&hub.knowledge);
}

#[tokio::test]
async fn links_inside_the_skill_are_never_followed() {
    let hub = hub();
    let outside = hub.home.join("outside");
    write(&outside.join("secret.md"), "secret\n");
    let pdf = hub.knowledge.join("skills/pdf");
    std::os::unix::fs::symlink(outside.join("secret.md"), pdf.join("leak.md")).unwrap();
    std::os::unix::fs::symlink(&outside, pdf.join("refs")).unwrap();
    git(&hub.knowledge, &["add", "-A"]);
    git(&hub.knowledge, &["commit", "-q", "-m", "links"]);
    let before = commits(&hub.knowledge);

    let page = get(&hub, "/skills/private/pdf/edit/leak.md").await;
    assert_eq!(page.status, StatusCode::BAD_REQUEST, "{}", page.body);
    assert!(page.body.contains("is a link"), "{}", page.body);
    let got = post(
        &hub,
        "/skills/private/pdf/edit/leak.md",
        &[("base", "x"), ("text", "pwned\n")],
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT, "{}", got.body);
    for fields in [
        vec![("op", "delete"), ("path", "leak.md")],
        vec![("op", "rename"), ("path", "leak.md"), ("to", "kept.md")],
        // A symlinked parent folder.
        vec![("op", "add"), ("path", "refs/new.md"), ("text", "x")],
        vec![
            ("op", "rename"),
            ("path", "references/notes.md"),
            ("to", "refs/notes.md"),
        ],
    ] {
        let mut fields = fields.clone();
        fields.push(("confirmed", "1"));
        let got = post(&hub, "/skills/private/pdf/files", &fields).await;
        assert_eq!(got.status, StatusCode::CONFLICT, "{fields:?}: {}", got.body);
        assert!(got.body.contains("is a link"), "{fields:?}: {}", got.body);
    }
    assert_eq!(
        fs::read_to_string(outside.join("secret.md")).unwrap(),
        "secret\n"
    );
    assert!(!outside.join("new.md").exists() && !outside.join("notes.md").exists());
    assert!(
        fs::symlink_metadata(pdf.join("leak.md"))
            .unwrap()
            .file_type()
            .is_symlink()
    );
    assert_eq!(commits(&hub.knowledge), before);
    status_clean(&hub.knowledge);
}

#[tokio::test]
async fn only_text_within_the_size_limit() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    let blob = get(&hub, "/skills/private/pdf/edit/blob.dat").await;
    assert_eq!(blob.status, StatusCode::BAD_REQUEST);
    assert!(blob.body.contains("isn't text"), "{}", blob.body);
    let big = "x".repeat(256 * 1024 + 1);
    let got = post(
        &hub,
        "/skills/private/pdf/files",
        &[
            ("op", "add"),
            ("path", "big.txt"),
            ("text", &big),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(
        got.body.contains("over 256 KiB"),
        "{}",
        &got.body[..got.body.len().min(400)]
    );
    let nul = post(
        &hub,
        "/skills/private/pdf/files",
        &[
            ("op", "add"),
            ("path", "nul.txt"),
            ("text", "a\0b"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(nul.status, StatusCode::CONFLICT);
    assert!(nul.body.contains("NUL"), "{}", nul.body);
    // A save of a file too big to edit.
    let page = get(&hub, "/skills/private/pdf/edit/references/notes.md").await;
    let got = post(
        &hub,
        "/skills/private/pdf/edit/references/notes.md",
        &[("base", &base_of(&page.body)), ("text", &big)],
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(!hub.knowledge.join("skills/pdf/big.txt").exists());
    assert!(!hub.knowledge.join("skills/pdf/nul.txt").exists());
    assert_eq!(commits(&hub.knowledge), before);
    status_clean(&hub.knowledge);
}

#[tokio::test]
async fn without_a_session_nothing_opens_or_changes() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    for url in [
        "/skills/private/pdf/edit/scripts/run.sh",
        "/skills/private/pdf/add",
        "/skills/private/pdf/rename/scripts/run.sh",
        "/skills/private/pdf/delete/scripts/run.sh",
    ] {
        let got = get_as(&hub, url, false).await;
        assert_eq!(got.status, StatusCode::SEE_OTHER, "{url}");
        assert!(
            got.location.starts_with("/signin?next="),
            "{url}: {}",
            got.location
        );
    }
    let signed_out = As {
        signed_in: false,
        ..OWNER
    };
    let stale = As {
        good_csrf: false,
        ..OWNER
    };
    for who in [
        signed_out,
        stale,
        As {
            json: true,
            ..stale
        },
    ] {
        let got = post_as(
            &hub,
            "/skills/private/pdf/files",
            &[
                ("op", "delete"),
                ("path", "scripts/run.sh"),
                ("confirmed", "1"),
            ],
            who,
        )
        .await;
        assert_eq!(got.status, StatusCode::FORBIDDEN, "{}", got.body);
        let got = post_as(
            &hub,
            "/skills/private/pdf/edit/scripts/run.sh",
            &[("base", "x"), ("text", "pwned\n")],
            who,
        )
        .await;
        assert_eq!(got.status, StatusCode::FORBIDDEN, "{}", got.body);
    }
    // A request from another origin.
    let req = Request::post("/skills/private/pdf/files")
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, "https://evil.test")
        .header(header::COOKIE, format!("{COOKIE}={}", hub.cookie))
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .body(Body::from(format!(
            "csrf={}&op=delete&path=scripts%2Frun.sh&confirmed=1",
            enc(&hub.csrf)
        )))
        .unwrap();
    assert_eq!(send(&hub, req).await.status, StatusCode::FORBIDDEN);
    assert!(hub.knowledge.join("skills/pdf/scripts/run.sh").exists());
    assert_eq!(commits(&hub.knowledge), before);
    // Signed out, the file page offers no changes.
    let viewer = get_as(&hub, "/skills/private/pdf/files/scripts/run.sh", false).await;
    assert!(!viewer.body.contains("Rename…"), "{}", viewer.body);
}

#[tokio::test]
async fn a_project_skill_commits_to_main_only() {
    let hub = hub();
    let before = commits(&hub.shop);
    let page = get(&hub, "/skills/shop/stock/edit/notes.md").await;
    assert_eq!(page.status, StatusCode::OK);
    assert!(
        page.body.contains("Saving commits to shop"),
        "{}",
        page.body
    );
    let done = post(
        &hub,
        "/skills/shop/stock/edit/notes.md",
        &[("base", &base_of(&page.body)), ("text", "Count twice\n")],
    )
    .await;
    assert_eq!(done.status, StatusCode::SEE_OTHER, "{}", done.body);
    assert_eq!(commits(&hub.shop), before + 1);
    status_clean(&hub.shop);

    git(&hub.shop, &["checkout", "-q", "-b", "feature"]);
    let got = post(
        &hub,
        "/skills/shop/stock/files",
        &[
            ("op", "add"),
            ("path", "more.md"),
            ("text", "x"),
            ("confirmed", "1"),
        ],
    )
    .await;
    assert_eq!(got.status, StatusCode::CONFLICT);
    assert!(got.body.contains("not main"), "{}", got.body);
    assert!(!hub.shop.join(".agents/skills/stock/more.md").exists());
}

#[tokio::test]
async fn the_pages_offer_the_changes_to_a_signed_in_owner() {
    let hub = hub();
    let skill = get(&hub, "/skills/private/pdf").await;
    assert!(
        skill.body.contains("href=\"/skills/private/pdf/add\""),
        "{}",
        skill.body
    );
    let viewer = get(&hub, "/skills/private/pdf/files/scripts/run.sh").await;
    assert!(
        viewer
            .body
            .contains("href=\"/skills/private/pdf/edit/scripts/run.sh\"")
    );
    assert!(
        viewer
            .body
            .contains("href=\"/skills/private/pdf/rename/scripts/run.sh\"")
    );
    assert!(
        viewer
            .body
            .contains("href=\"/skills/private/pdf/delete/scripts/run.sh\"")
    );
    let skill_md = get(&hub, "/skills/private/pdf/files/SKILL.md").await;
    assert!(skill_md.body.contains("href=\"/skills/private/pdf/edit\""));
    assert!(!skill_md.body.contains("/rename/"));
    // Not text: no editor offered.
    let blob = get(&hub, "/skills/private/pdf/files/blob.dat").await;
    assert!(!blob.body.contains("/edit/blob.dat"), "{}", blob.body);
    assert!(blob.body.contains("/rename/blob.dat"));
}

/// A key pasted into a skill's file is refused, whether the file is edited or added, and
/// nothing is written or committed; the refusal names the line, never the key.
#[tokio::test]
async fn a_secret_in_a_skill_file_is_refused_when_edited_or_added() {
    let hub = hub();
    let before = commits(&hub.knowledge);
    // Built here, so no key-shaped literal sits in the source.
    let key = format!("{}{}", "tskey-auth-", "kQ7xK2mP9vR4CNTRL-tY8wZ3nB6cF1hJ5");
    let text = format!("# Notes\nLogin with {key}\n");
    let page = get(&hub, "/skills/private/pdf/edit/references/notes.md").await;
    let got = post(
        &hub,
        "/skills/private/pdf/edit/references/notes.md",
        &[("base", &base_of(&page.body)), ("text", &text)],
    )
    .await;
    assert!(got.body.contains("secrets never go in git"), "{}", got.body);
    assert!(
        got.body.contains("Line 2 of references/notes.md"),
        "{}",
        got.body
    );

    for confirmed in ["", "1"] {
        let got = post(
            &hub,
            "/skills/private/pdf/files",
            &[
                ("op", "add"),
                ("path", "references/key.md"),
                ("text", &text),
                ("confirmed", confirmed),
            ],
        )
        .await;
        assert!(got.body.contains("secrets never go in git"), "{}", got.body);
    }
    assert!(!hub.knowledge.join("skills/pdf/references/key.md").exists());
    assert!(
        !fs::read_to_string(hub.knowledge.join("skills/pdf/references/notes.md"))
            .unwrap()
            .contains(&key)
    );
    assert_eq!(commits(&hub.knowledge), before);
}
