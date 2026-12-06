//! `mixtaped artifacts` and the machines' Artifacts copy against a real hub on a real
//! socket (decision 0111): the CLI turns Artifacts on, publishes a folder (only changed
//! files go up), pulls and exports it; a machine's own token publishes as an agent and is
//! refused the owner's commands; the copy a machine keeps fills from the hub over HTTP,
//! and a second sync the hub answers `304` writes nothing, as does one that can't reach it.

use std::fs;
use std::path::{Path, PathBuf};
use std::process::{Command, ExitCode};
use std::sync::Arc;
use std::time::Duration;

use axum::body::Body;
use axum::http::Request;
use mixtape_client::artifacts::mirror;
use mixtape_client::cli::{Live, run as cli_run};
use mixtape_client::http::HubTrees;
use mixtape_core::artifacts::port::ArtifactStore;
use mixtape_core::artifacts::{SiteSlug, VersionNo};
use mixtape_fs::Sources;
use mixtape_fs::artifacts::FsArtifactStore;
use mixtape_web::{AppState, ArtifactConfig, Writer};

mod serve;

const LOGIN: &str = "owner@github";

fn git(dir: &Path, args: &[&str]) {
    let out = Command::new("git")
        .args(args)
        .current_dir(dir)
        .env_remove("GIT_DIR")
        .env_remove("GIT_WORK_TREE")
        .env_remove("GIT_INDEX_FILE")
        .output()
        .unwrap();
    assert!(out.status.success(), "git {args:?}");
}

struct Hub {
    _tmp: tempfile::TempDir,
    root: PathBuf,
    url: String,
    store: Arc<FsArtifactStore>,
    cli: String,
    machine: String,
}

/// The hub on a socket, every request arriving as the owner's tailnet login.
async fn hub() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let root = tmp.path().canonicalize().unwrap();
    let knowledge = root.join("Knowledge");
    fs::create_dir_all(&knowledge).unwrap();
    git(&knowledge, &["init", "-q", "-b", "main"]);
    git(&knowledge, &["config", "user.name", "Test"]);
    git(
        &knowledge,
        &["config", "user.email", "test@example.invalid"],
    );
    git(&knowledge, &["config", "commit.gpgsign", "false"]);
    fs::write(knowledge.join("AGENTS.md"), "# Rules\n").unwrap();
    git(&knowledge, &["add", "-A"]);
    git(&knowledge, &["commit", "-q", "-m", "start"]);
    let sources = Sources {
        home: root.clone(),
        knowledge,
        public_skills: None,
        projects: Vec::new(),
    };
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let url = format!("http://{}", listener.local_addr().unwrap());
    let state_dir = root.join("state");
    let writer = Writer::open("https://hub.test", &state_dir, Duration::ZERO).unwrap();
    let (_, cli) = writer.tokens.create("desk").unwrap();
    let paired = writer.clients.pair("laptop", "owner", None).unwrap();
    let store =
        Arc::new(FsArtifactStore::open(&state_dir.join("artifacts"), 50 << 20, [7; 32]).unwrap());
    let config = ArtifactConfig {
        public_url: Some("https://share.test".into()),
        bind: Some("127.0.0.1:8787".into()),
        dns_resolver: None,
    };
    let state = AppState::new(sources, "hub", vec!["laptop".to_owned()], Some(writer))
        .with_artifacts(store.clone(), config);
    let app = serve::hub(state, LOGIN).layer(axum::middleware::map_request(
        |mut req: Request<Body>| async move {
            req.headers_mut()
                .insert("tailscale-user-login", LOGIN.parse().unwrap());
            req
        },
    ));
    tokio::spawn(async move { axum::serve(listener, app).await.unwrap() });
    Hub {
        _tmp: tmp,
        root,
        url,
        store,
        cli,
        machine: paired.token,
    }
}

/// `mixtaped <noun> <args…>` with `token`, as `main` runs it.
async fn mixtaped(hub: &str, token: &str, noun: &str, args: &[&str]) -> Result<(), String> {
    let (hub, token, noun) = (hub.to_owned(), token.to_owned(), noun.to_owned());
    let args: Vec<String> = args.iter().map(|s| (*s).to_owned()).collect();
    tokio::task::spawn_blocking(move || {
        let mut io = Live { hub, token };
        let args: Vec<&str> = args.iter().map(String::as_str).collect();
        cli_run(&mut io, &noun, &args).map(|_: ExitCode| ())
    })
    .await
    .unwrap()
}

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

/// Every path under `dir` with its modified time and bytes (links as their target).
fn snapshot(dir: &Path) -> Vec<(PathBuf, String)> {
    let mut out = Vec::new();
    let mut stack = vec![dir.to_path_buf()];
    while let Some(d) = stack.pop() {
        let Ok(meta) = fs::symlink_metadata(&d) else {
            continue;
        };
        let what = if meta.file_type().is_symlink() {
            format!("link {}", fs::read_link(&d).unwrap().display())
        } else if meta.is_dir() {
            for e in fs::read_dir(&d).unwrap() {
                stack.push(e.unwrap().path());
            }
            format!("dir {:?}", meta.modified().unwrap())
        } else {
            format!(
                "file {:?} {:?}",
                meta.modified().unwrap(),
                fs::read(&d).unwrap()
            )
        };
        out.push((d, what));
    }
    out.sort();
    out
}

#[tokio::test(flavor = "multi_thread")]
#[allow(clippy::too_many_lines)]
async fn the_cli_publishes_and_a_machine_keeps_a_copy() {
    let h = hub().await;
    let slug = SiteSlug::new("site").unwrap();

    // Off: the CLI's commands answer the hub's 404, until the CLI turns it on.
    let off = mixtaped(&h.url, &h.cli, "artifacts", &["list"]).await;
    assert!(off.is_err(), "{off:?}");
    mixtaped(&h.url, &h.cli, "settings", &["artifacts", "on"])
        .await
        .unwrap();

    let site = h.root.join("work/site");
    write(&site.join("index.html"), "<h1>one</h1>");
    write(&site.join("css/site.css"), "h1{}");
    write(&site.join(".git/HEAD"), "ref: x");
    write(&site.join(".DS_Store"), "x");
    let dir = site.to_str().unwrap();
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &["publish", dir, "--slug", "site"],
    )
    .await
    .unwrap();
    let a = h.store.get(&slug).unwrap().unwrap();
    assert_eq!(a.live, VersionNo::new(1));
    let v1 = h
        .store
        .manifest(&slug, VersionNo::new(1).unwrap())
        .unwrap()
        .unwrap();
    let paths: Vec<&str> = v1
        .files
        .keys()
        .map(mixtape_core::artifacts::FilePath::as_str)
        .collect();
    assert_eq!(paths, ["css/site.css", "index.html"]);

    // Only what changed goes up.
    write(&site.join("index.html"), "<h1>two</h1>");
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &["publish", dir, "--slug", "site", "--message", "Two"],
    )
    .await
    .unwrap();
    let v2 = h
        .store
        .manifest(&slug, VersionNo::new(2).unwrap())
        .unwrap()
        .unwrap();
    assert_eq!(v2.new_bytes, b"<h1>two</h1>".len() as u64);
    assert_eq!(v2.message, "Two");

    // A single page, as the front page.
    let page = h.root.join("work/report.html");
    write(&page, "<p>report</p>");
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &["publish", page.to_str().unwrap(), "--slug", "report"],
    )
    .await
    .unwrap();
    let report = SiteSlug::new("report").unwrap();
    let r1 = h
        .store
        .manifest(&report, VersionNo::new(1).unwrap())
        .unwrap()
        .unwrap();
    assert_eq!(r1.files.keys().next().unwrap().as_str(), "index.html");

    // Rollback, pull and export.
    mixtaped(&h.url, &h.cli, "artifacts", &["rollback", "site"])
        .await
        .unwrap();
    assert_eq!(h.store.get(&slug).unwrap().unwrap().live, VersionNo::new(1));
    let pulled = h.root.join("pulled");
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &[
            "pull",
            "site",
            "--version",
            "2",
            "--out",
            pulled.to_str().unwrap(),
        ],
    )
    .await
    .unwrap();
    assert_eq!(
        fs::read_to_string(pulled.join("index.html")).unwrap(),
        "<h1>two</h1>"
    );
    assert_eq!(
        fs::read_to_string(pulled.join("css/site.css")).unwrap(),
        "h1{}"
    );
    let zip = h.root.join("site.zip");
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &["export", "site", "--out", zip.to_str().unwrap()],
    )
    .await
    .unwrap();
    assert!(fs::read(&zip).unwrap().starts_with(b"PK"));

    // A machine's own token is an agent's: it publishes, and is refused the owner's.
    write(&site.join("index.html"), "<h1>agent</h1>");
    mixtaped(
        &h.url,
        &h.machine,
        "artifacts",
        &["publish", dir, "--slug", "site"],
    )
    .await
    .unwrap();
    let a = h.store.get(&slug).unwrap().unwrap();
    assert_eq!(
        a.live,
        VersionNo::new(3),
        "private: an agent's publish goes live"
    );
    for cmd in [
        &["visibility", "site", "public"][..],
        &["share", "site"],
        &["delete", "site"],
        &["domains"],
    ] {
        let r = mixtaped(&h.url, &h.machine, "artifacts", cmd).await;
        assert!(r.is_err(), "{cmd:?}: {r:?}");
    }
    let r = mixtaped(&h.url, &h.machine, "settings", &["artifacts", "off"]).await;
    assert!(r.is_err(), "{r:?}");
    mixtaped(
        &h.url,
        &h.cli,
        "artifacts",
        &["visibility", "site", "public"],
    )
    .await
    .unwrap();
    write(&site.join("index.html"), "<h1>agent again</h1>");
    mixtaped(
        &h.url,
        &h.machine,
        "artifacts",
        &["publish", dir, "--slug", "site"],
    )
    .await
    .unwrap();
    let a = h.store.get(&slug).unwrap().unwrap();
    assert_eq!(
        a.live,
        VersionNo::new(3),
        "public: an agent's publish waits"
    );
    assert_eq!(a.preview, VersionNo::new(4));
    let m4 = h
        .store
        .manifest(&slug, VersionNo::new(4).unwrap())
        .unwrap()
        .unwrap();
    assert!(matches!(
        m4.by,
        mixtape_core::artifacts::Publisher::Agent { .. }
    ));

    // The machine's copy, over HTTP with its own token.
    let copy = h.root.join("home/.local/share/mixtape/artifacts");
    let keep = h.root.join("kept");
    let src = || HubTrees {
        hub: h.url.clone(),
        token: h.machine.clone(),
    };
    let sync = {
        let (copy, keep) = (copy.clone(), keep.clone());
        move |src: HubTrees| {
            let (copy, keep) = (copy.clone(), keep.clone());
            tokio::task::spawn_blocking(move || mirror::sync(&copy, &src, u64::MAX, &keep))
        }
    };
    let done = sync(src()).await.unwrap().unwrap().unwrap();
    let mut added = done.added.clone();
    added.sort();
    assert_eq!(added, ["report--v1", "site--v3", "site--v4"]);
    assert_eq!(
        fs::read_to_string(copy.join("site/live/index.html")).unwrap(),
        "<h1>agent</h1>"
    );
    assert_eq!(
        fs::read_to_string(copy.join("site/preview/index.html")).unwrap(),
        "<h1>agent again</h1>"
    );

    let before = snapshot(&copy);
    assert!(sync(src()).await.unwrap().unwrap().is_none(), "304");
    assert_eq!(snapshot(&copy), before, "a 304 writes nothing");
    let down = HubTrees {
        hub: "http://127.0.0.1:9".into(),
        token: h.machine.clone(),
    };
    assert!(sync(down).await.unwrap().is_err());
    assert_eq!(
        snapshot(&copy),
        before,
        "an unreachable hub changes nothing"
    );

    // A promote moves the copy's link; the version that leaves goes.
    mixtaped(&h.url, &h.cli, "artifacts", &["promote", "site", "4"])
        .await
        .unwrap();
    let done = sync(src()).await.unwrap().unwrap().unwrap();
    assert_eq!(done.removed, ["site--v3"]);
    assert_eq!(
        fs::read_link(copy.join("site/live")).unwrap(),
        Path::new("v4")
    );
    assert!(!keep.exists(), "nothing of the owner's to keep");
}
