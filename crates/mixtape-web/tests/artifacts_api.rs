//! The artifacts API and the built-in MCP server's Artifacts tools, through the real
//! router (decision 0111): the CLI token acts as the owner, a paired machine's client token
//! (and its gateway token, through MCP) as an agent. An agent publishes, promotes what only
//! the owner sees and answers comments; it never changes who sees an artifact, and its
//! publish to anything others see lands in preview. Off, everything answers 404 or
//! "artifacts off", and no agent can turn Artifacts on.

use std::fs;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::Arc;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::artifacts::port::ArtifactStore;
use mixtape_core::artifacts::{ARTIFACTS_FILE, SiteSlug, Visibility};
use mixtape_fs::Sources;
use mixtape_fs::artifacts::FsArtifactStore;
use mixtape_web::{AppState, ArtifactConfig, Writer};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use tower::ServiceExt;

mod serve;

const ORIGIN: &str = "https://hub.test";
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
    assert!(
        out.status.success(),
        "git {args:?}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
}

struct Hub {
    _tmp: tempfile::TempDir,
    app: axum::Router,
    store: Arc<FsArtifactStore>,
    knowledge: PathBuf,
    state_dir: PathBuf,
    cli: String,
    machine: String,
    gateway: String,
}

struct Res {
    status: StatusCode,
    headers: HeaderMap,
    body: Vec<u8>,
}

impl Res {
    fn text(&self) -> String {
        String::from_utf8_lossy(&self.body).into_owned()
    }
    fn json(&self) -> Value {
        serde_json::from_slice(&self.body).unwrap_or(Value::Null)
    }
    fn header(&self, name: &str) -> String {
        self.headers
            .get(name)
            .map_or_else(String::new, |v| v.to_str().unwrap().to_owned())
    }
}

async fn send(app: &axum::Router, req: Request<Body>) -> Res {
    let res = app.clone().oneshot(req).await.unwrap();
    let status = res.status();
    let headers = res.headers().clone();
    let body = to_bytes(res.into_body(), 1 << 27).await.unwrap().to_vec();
    Res {
        status,
        headers,
        body,
    }
}

fn hex(b: &[u8]) -> String {
    hex_of(&Sha256::digest(b))
}

fn hex_of(b: &[u8]) -> String {
    b.iter().fold(String::new(), |mut out, x| {
        use std::fmt::Write as _;
        let _ = write!(out, "{x:02x}");
        out
    })
}

async fn hub() -> Hub {
    let tmp = tempfile::tempdir().unwrap();
    let home = tmp.path().canonicalize().unwrap();
    let knowledge = home.join("Knowledge");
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
        home: home.clone(),
        knowledge: knowledge.clone(),
        public_skills: None,
        projects: Vec::new(),
    };
    let state_dir = home.join("state");
    let writer = Writer::open(ORIGIN, &state_dir, Duration::ZERO).unwrap();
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
    let app = serve::hub(state, LOGIN);
    let mint = Request::post("/api/gateway/token")
        .header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {}", paired.token))
        .body(Body::empty())
        .unwrap();
    let r = send(&app, mint).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let gateway = r.json()["token"].as_str().unwrap().to_owned();
    Hub {
        _tmp: tmp,
        app,
        store,
        knowledge,
        state_dir,
        cli,
        machine: paired.token,
        gateway,
    }
}

fn call(token: Option<&str>, method: &str, path: &str, kind: &str, body: Vec<u8>) -> Request<Body> {
    let mut b = Request::builder()
        .method(method)
        .uri(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::CONTENT_TYPE, kind);
    if let Some(t) = token {
        b = b.header(header::AUTHORIZATION, format!("Bearer {t}"));
    }
    b.body(Body::from(body)).unwrap()
}

impl Hub {
    async fn get(&self, token: &str, path: &str) -> Res {
        send(
            &self.app,
            call(Some(token), "GET", path, "application/json", Vec::new()),
        )
        .await
    }

    async fn post(&self, token: &str, path: &str, body: &Value) -> Res {
        send(
            &self.app,
            call(
                Some(token),
                "POST",
                path,
                "application/json",
                serde_json::to_vec(body).unwrap(),
            ),
        )
        .await
    }

    async fn turn(&self, on: bool) {
        let r = self
            .post(
                &self.cli,
                "/api/admin/settings/artifacts",
                &json!({ "enabled": on }),
            )
            .await;
        assert_eq!(r.status, StatusCode::OK, "{}", r.text());
        assert_eq!(r.json()["committed"], true, "{}", r.text());
    }

    /// start, the missing blobs, finish: as `mixtaped artifacts publish` does.
    async fn publish(&self, token: &str, slug: &str, files: &[(&str, &[u8])], target: &str) -> Res {
        let wire: Vec<_> = files
            .iter()
            .map(|(p, b)| json!({ "path": p, "sha256": hex(b), "size": b.len() }))
            .collect();
        let r = self
            .post(
                token,
                &format!("/api/artifacts/{slug}/publish/start"),
                &json!({ "slug": "ignored", "files": wire, "message": "m", "target": target }),
            )
            .await;
        if r.status != StatusCode::OK {
            return r;
        }
        let started = r.json();
        let draft = started["draft"].as_str().unwrap().to_owned();
        for (_, b) in files {
            let sha = hex(b);
            if started["missing"]
                .as_array()
                .unwrap()
                .contains(&Value::String(sha.clone()))
            {
                let up = send(
                    &self.app,
                    call(
                        Some(token),
                        "PUT",
                        &format!("/api/artifacts/{slug}/draft/{draft}/blob/{sha}"),
                        "application/octet-stream",
                        b.to_vec(),
                    ),
                )
                .await;
                assert_eq!(up.status, StatusCode::OK, "{}", up.text());
            }
        }
        self.post(
            token,
            &format!("/api/artifacts/{slug}/draft/{draft}/finish"),
            &json!({}),
        )
        .await
    }

    async fn rpc(&self, payload: Value) -> Value {
        let r = send(
            &self.app,
            call(
                Some(&self.gateway),
                "POST",
                "/gateway/mixtape",
                "application/json",
                payload.to_string().into_bytes(),
            ),
        )
        .await;
        assert_eq!(r.status, StatusCode::OK, "{}", r.text());
        r.json()
    }

    async fn tool(&self, name: &str, arguments: Value) -> (bool, Value, String) {
        let resp = self
            .rpc(json!({
                "jsonrpc": "2.0", "id": 1, "method": "tools/call",
                "params": { "name": name, "arguments": arguments }
            }))
            .await;
        assert!(resp.get("error").is_none(), "{resp}");
        let text = resp["result"]["content"][0]["text"]
            .as_str()
            .unwrap()
            .to_owned();
        (
            resp["result"]["isError"].as_bool().unwrap_or(false),
            serde_json::from_str(&text).unwrap_or(Value::Null),
            text,
        )
    }

    async fn tool_names(&self) -> Vec<String> {
        let list = self
            .rpc(json!({ "jsonrpc": "2.0", "id": 2, "method": "tools/list" }))
            .await;
        list["result"]["tools"]
            .as_array()
            .unwrap()
            .iter()
            .map(|t| t["name"].as_str().unwrap().to_owned())
            .collect()
    }

    /// The use log, once it holds `needle` (it is written off the request's thread).
    async fn log_with(&self, needle: &str) -> String {
        for _ in 0..200 {
            let text =
                fs::read_to_string(self.state_dir.join("gateway-log.jsonl")).unwrap_or_default();
            if text.contains(needle) {
                return text;
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
        panic!("the use log never held {needle}");
    }

    fn artifact(&self, slug: &str) -> mixtape_core::artifacts::Artifact {
        self.store
            .get(&SiteSlug::new(slug).unwrap())
            .unwrap()
            .unwrap()
    }
}

const SITE: &[(&str, &[u8])] = &[
    (
        "index.html",
        b"<!doctype html><h1>Hello</h1><script src=app.js></script>",
    ),
    ("app.js", b"console.log('hi')"),
];

const ARTIFACT_TOOLS: [&str; 7] = [
    "list_artifacts",
    "read_artifact",
    "read_artifact_file",
    "publish_artifact",
    "promote_artifact",
    "list_artifact_comments",
    "reply_artifact_comment",
];

// ---------------------------------------------------------------- the switch

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn off_everything_answers_404_and_only_the_cli_turns_it_on() {
    let hub = hub().await;
    for t in [&hub.cli, &hub.machine] {
        for path in [
            "/api/artifacts/index",
            "/api/artifacts/site",
            "/api/artifacts/site/v/1",
            &format!("/api/artifacts/blob/{}", hex(b"x")),
            "/api/admin/artifacts/domains",
        ] {
            assert_eq!(
                hub.get(t, path).await.status,
                StatusCode::NOT_FOUND,
                "{path}"
            );
        }
        let r = hub
            .post(
                t,
                "/api/artifacts/site/publish/start",
                &json!({ "slug": "site", "files": [] }),
            )
            .await;
        assert_eq!(r.status, StatusCode::NOT_FOUND);
    }
    // MCP: no artifact tool is listed, and a call is refused as off.
    let names = hub.tool_names().await;
    for t in ARTIFACT_TOOLS {
        assert!(!names.contains(&t.to_owned()), "{t} listed while off");
    }
    let (err, _, text) = hub.tool("list_artifacts", json!({})).await;
    assert!(err);
    assert!(text.contains("Artifacts is off on this hub"), "{text}");
    let (err, _, _) = hub
        .tool(
            "publish_artifact",
            json!({ "slug": "x", "files": [{ "path": "index.html", "content": "hi" }] }),
        )
        .await;
    assert!(err);
    hub.log_with("\"reason\":\"artifacts off\"").await;

    // A machine's token can't flip the switch; nothing can without a token.
    let r = hub
        .post(
            &hub.machine,
            "/api/admin/settings/artifacts",
            &json!({ "enabled": true }),
        )
        .await;
    assert_eq!(r.status, StatusCode::UNAUTHORIZED);
    let r = send(
        &hub.app,
        call(
            None,
            "GET",
            "/api/artifacts/index",
            "application/json",
            Vec::new(),
        ),
    )
    .await;
    assert_eq!(
        r.status,
        StatusCode::NOT_FOUND,
        "off answers 404 before any token"
    );
    assert!(!hub.knowledge.join(ARTIFACTS_FILE).exists());

    hub.turn(true).await;
    assert!(
        fs::read_to_string(hub.knowledge.join(ARTIFACTS_FILE))
            .unwrap()
            .contains("enabled = true")
    );
    assert_eq!(
        hub.get(&hub.machine, "/api/artifacts/index").await.status,
        StatusCode::OK
    );
    let r = send(
        &hub.app,
        call(
            None,
            "GET",
            "/api/artifacts/index",
            "application/json",
            Vec::new(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::UNAUTHORIZED, "on, a token is needed");
    let names = hub.tool_names().await;
    for t in ARTIFACT_TOOLS {
        assert!(names.contains(&t.to_owned()), "{t} not listed while on");
    }
    for n in &names {
        for word in ["visib", "share", "domain", "delete_art", "restore"] {
            assert!(
                !n.contains(word),
                "{n} would let an agent change who sees an artifact"
            );
        }
    }

    hub.turn(false).await;
    assert_eq!(
        hub.get(&hub.cli, "/api/artifacts/index").await.status,
        StatusCode::NOT_FOUND
    );
}

// ---------------------------------------------------------------- a machine as an agent

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn a_machine_publishes_reads_promotes_and_answers_comments() {
    let hub = hub().await;
    hub.turn(true).await;

    let r = hub.publish(&hub.machine, "site", SITE, "live").await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert_eq!(
        r.json()["target"],
        "live",
        "a new private artifact goes live"
    );
    assert_eq!(hub.artifact("site").live.unwrap().get(), 1);
    let by = hub
        .store
        .manifest(
            &SiteSlug::new("site").unwrap(),
            mixtape_core::artifacts::VersionNo::new(1).unwrap(),
        )
        .unwrap()
        .unwrap()
        .by;
    assert_eq!(
        by,
        mixtape_core::artifacts::Publisher::Agent {
            machine: "laptop".into()
        }
    );

    // The index: an ETag, and 304 while nothing changed.
    let idx = hub.get(&hub.machine, "/api/artifacts/index").await;
    assert_eq!(idx.status, StatusCode::OK);
    let etag = idx.header("etag");
    assert!(etag.starts_with('"'), "{etag}");
    assert_eq!(idx.json()["artifacts"][0]["slug"], "site");
    let mut req = call(
        Some(&hub.machine),
        "GET",
        "/api/artifacts/index",
        "application/json",
        Vec::new(),
    );
    req.headers_mut()
        .insert(header::IF_NONE_MATCH, etag.parse().unwrap());
    let r = send(&hub.app, req).await;
    assert_eq!(r.status, StatusCode::NOT_MODIFIED);
    assert_eq!(r.text(), "");

    // The manifest and its blobs, and no blob nobody names.
    let m = hub.get(&hub.machine, "/api/artifacts/site/v/1").await;
    assert_eq!(m.status, StatusCode::OK, "{}", m.text());
    assert_eq!(m.json()["files"]["app.js"]["size"], 17);
    let b = hub
        .get(
            &hub.machine,
            &format!("/api/artifacts/blob/{}", hex(b"console.log('hi')")),
        )
        .await;
    assert_eq!(b.status, StatusCode::OK);
    assert_eq!(b.body, b"console.log('hi')");
    assert_eq!(
        b.header("cache-control"),
        "private, max-age=31536000, immutable"
    );
    assert_eq!(b.header("content-type"), "application/octet-stream");
    assert_eq!(b.header("content-encoding"), "");
    let stray = b"uploaded but never published";
    let r = send(
        &hub.app,
        call(
            Some(&hub.machine),
            "PUT",
            &format!("/api/artifacts/site/draft/x/blob/{}", hex(stray)),
            "application/octet-stream",
            stray.to_vec(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(
        hub.get(&hub.machine, &format!("/api/artifacts/blob/{}", hex(stray)))
            .await
            .status,
        StatusCode::NOT_FOUND
    );
    // A body that isn't what its hash says is refused.
    let r = send(
        &hub.app,
        call(
            Some(&hub.machine),
            "PUT",
            &format!("/api/artifacts/site/draft/x/blob/{}", hex(b"one")),
            "application/octet-stream",
            b"two".to_vec(),
        ),
    )
    .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST, "{}", r.text());

    // A second version changes the index's ETag; promote goes back to v1 (private).
    let r = hub
        .publish(&hub.machine, "site", &[("index.html", b"v2")], "live")
        .await;
    assert_eq!(r.status, StatusCode::OK);
    let mut req = call(
        Some(&hub.machine),
        "GET",
        "/api/artifacts/index",
        "application/json",
        Vec::new(),
    );
    req.headers_mut()
        .insert(header::IF_NONE_MATCH, etag.parse().unwrap());
    assert_eq!(send(&hub.app, req).await.status, StatusCode::OK);
    let r = hub
        .post(
            &hub.machine,
            "/api/artifacts/site/promote",
            &json!({ "version": 1 }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert_eq!(hub.artifact("site").live.unwrap().get(), 1);
    let shown = hub.get(&hub.machine, "/api/artifacts/site").await;
    assert_eq!(shown.json()["versions"].as_array().unwrap().len(), 2);
    assert_eq!(shown.json()["versions"][0]["version"], 2, "newest first");

    // Comments: the owner asks, the machine answers; only the owner resolves.
    let c = hub
        .post(
            &hub.cli,
            "/api/artifacts/site/comments",
            &json!({ "version": 1, "path": "index.html", "body": "Bigger title" }),
        )
        .await;
    assert_eq!(c.status, StatusCode::OK, "{}", c.text());
    let id = c.json()["id"].as_str().unwrap().to_owned();
    let reply = hub
        .post(
            &hub.machine,
            "/api/artifacts/site/comments",
            &json!({ "reply_to": id, "body": "Done in v3" }),
        )
        .await;
    assert_eq!(reply.status, StatusCode::OK, "{}", reply.text());
    assert_eq!(
        reply.json()["version"],
        1,
        "a reply takes its comment's version"
    );
    assert_eq!(reply.json()["path"], "index.html");
    let r = hub
        .post(
            &hub.machine,
            "/api/artifacts/site/comments",
            &json!({ "resolve": id }),
        )
        .await;
    assert_eq!(r.status, StatusCode::FORBIDDEN, "{}", r.text());
    let list = hub
        .get(&hub.machine, "/api/artifacts/site/comments?unresolved=true")
        .await;
    assert_eq!(list.json()["comments"].as_array().unwrap().len(), 2);
    let r = hub
        .post(
            &hub.cli,
            "/api/artifacts/site/comments",
            &json!({ "resolve": id }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let list = hub
        .get(&hub.machine, "/api/artifacts/site/comments?unresolved=true")
        .await;
    assert_eq!(list.json()["comments"].as_array().unwrap().len(), 1);

    // Export, then the same bytes published again as a zip by the machine.
    let z = hub
        .get(&hub.machine, "/api/artifacts/site/export.zip?v=1")
        .await;
    assert_eq!(z.status, StatusCode::OK);
    assert_eq!(&z.body[..4], b"PK\x03\x04");
    let up = send(
        &hub.app,
        call(
            Some(&hub.machine),
            "POST",
            "/api/artifacts/copy/zip?title=Copy&target=preview",
            "application/zip",
            z.body.clone(),
        ),
    )
    .await;
    assert_eq!(up.status, StatusCode::OK, "{}", up.text());
    assert_eq!(up.json()["target"], "preview");
    assert_eq!(hub.artifact("copy").title, "Copy");

    // A secret refuses the publish, and the answer never repeats it.
    let key = concat!("gh", "p_", "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5");
    let page = format!("<p>token = {key}</p>\n");
    let r = hub
        .publish(
            &hub.machine,
            "leak",
            &[("index.html", page.as_bytes())],
            "live",
        )
        .await;
    assert_eq!(r.status, StatusCode::UNPROCESSABLE_ENTITY, "{}", r.text());
    assert!(!r.text().contains(key));
    assert!(
        hub.store
            .get(&SiteSlug::new("leak").unwrap())
            .unwrap()
            .is_none()
    );

    // A reserved name can't be made, so the index and blob routes stay reachable.
    let r = hub.publish(&hub.machine, "index", SITE, "live").await;
    assert_eq!(r.status, StatusCode::NOT_FOUND, "{}", r.text());
    assert!(r.text().contains("reserved"), "{}", r.text());
}

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn a_machine_token_never_changes_who_sees_an_artifact() {
    let hub = hub().await;
    hub.turn(true).await;
    assert_eq!(
        hub.publish(&hub.cli, "site", SITE, "live").await.status,
        StatusCode::OK
    );
    let owner_only: [(&str, &str, Value); 10] = [
        (
            "POST",
            "/api/admin/artifacts/site/visibility",
            json!({ "visibility": "public" }),
        ),
        ("GET", "/api/admin/artifacts/site/shares", Value::Null),
        (
            "POST",
            "/api/admin/artifacts/site/shares",
            json!({ "label": "x" }),
        ),
        (
            "POST",
            "/api/admin/artifacts/site/shares/abc/revoke",
            json!({}),
        ),
        ("POST", "/api/admin/artifacts/site/delete", json!({})),
        ("POST", "/api/admin/artifacts/site/restore", json!({})),
        ("GET", "/api/admin/artifacts/domains", Value::Null),
        (
            "POST",
            "/api/admin/artifacts/domains",
            json!({ "name": "docs.example.org" }),
        ),
        (
            "POST",
            "/api/admin/artifacts/domains/attach",
            json!({ "name": "docs.example.org", "target": "site" }),
        ),
        (
            "POST",
            "/api/admin/artifacts/domains/remove",
            json!({ "name": "docs.example.org" }),
        ),
    ];
    for (method, path, body) in &owner_only {
        let bytes = if body.is_null() {
            Vec::new()
        } else {
            serde_json::to_vec(body).unwrap()
        };
        let r = send(
            &hub.app,
            call(
                Some(&hub.machine),
                method,
                path,
                "application/json",
                bytes.clone(),
            ),
        )
        .await;
        assert_eq!(
            r.status,
            StatusCode::FORBIDDEN,
            "{method} {path}: {}",
            r.text()
        );
        let r = send(
            &hub.app,
            call(None, method, path, "application/json", bytes),
        )
        .await;
        assert_eq!(r.status, StatusCode::UNAUTHORIZED, "{method} {path}");
    }
    let a = hub.artifact("site");
    assert_eq!(a.visibility, Visibility::Private);
    assert!(a.deleted_at.is_none());
    assert_eq!(hub.store.shares(&a.slug).unwrap(), Vec::new());
    assert_eq!(hub.store.domains().unwrap(), Vec::new());
}

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn an_agent_publish_to_what_others_see_lands_in_preview() {
    let hub = hub().await;
    hub.turn(true).await;
    assert_eq!(
        hub.publish(&hub.cli, "site", SITE, "live").await.status,
        StatusCode::OK
    );

    // Public: the machine's live publish lands in preview, and it can't promote it.
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/site/visibility",
            &json!({ "visibility": "public" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let r = hub
        .publish(&hub.machine, "site", &[("index.html", b"agent")], "live")
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert_eq!(r.json()["target"], "preview");
    let a = hub.artifact("site");
    assert_eq!((a.live.unwrap().get(), a.preview.unwrap().get()), (1, 2));
    let r = hub
        .post(
            &hub.machine,
            "/api/artifacts/site/promote",
            &json!({ "version": 2 }),
        )
        .await;
    assert_eq!(r.status, StatusCode::FORBIDDEN, "{}", r.text());
    let r = send(
        &hub.app,
        call(
            Some(&hub.machine),
            "POST",
            "/api/artifacts/site/zip",
            "application/zip",
            hub.get(&hub.cli, "/api/artifacts/site/export.zip?v=1")
                .await
                .body,
        ),
    )
    .await;
    assert_eq!(r.json()["target"], "preview", "a zip too: {}", r.text());

    // Private again but shared: still preview.
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/site/visibility",
            &json!({ "visibility": "private" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK);
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/site/shares",
            &json!({ "label": "team", "expires": "7d" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let r = hub
        .publish(&hub.machine, "site", &[("index.html", b"agent 2")], "live")
        .await;
    assert_eq!(r.json()["target"], "preview");
    // The owner's CLI publishes live all the same.
    let r = hub
        .publish(&hub.cli, "site", &[("index.html", b"owner")], "live")
        .await;
    assert_eq!(r.json()["target"], "live");
}

// ---------------------------------------------------------------- the owner's CLI

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn the_cli_token_runs_the_whole_lifecycle() {
    let hub = hub().await;
    hub.turn(true).await;
    assert_eq!(
        hub.publish(&hub.cli, "site", SITE, "live").await.status,
        StatusCode::OK
    );

    // A share link: its URL once, never its token in the listing.
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/site/shares",
            &json!({ "label": "review", "expires": "30d", "password": "hunter-two-words", "version": 1 }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let url = r.json()["url"].as_str().unwrap().to_owned();
    assert!(url.starts_with("https://share.test/s/"), "{url}");
    let id = r.json()["share"]["id"].as_str().unwrap().to_owned();
    let list = hub.get(&hub.cli, "/api/admin/artifacts/site/shares").await;
    let token = url.trim_end_matches('/').rsplit('/').next().unwrap();
    assert!(!list.text().contains(token));
    assert_eq!(list.json()["shares"][0]["password"], true);
    assert_eq!(list.json()["shares"][0]["live"], true);
    let r = hub
        .post(
            &hub.cli,
            &format!("/api/admin/artifacts/site/shares/{id}/revoke"),
            &json!({}),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK);
    let list = hub.get(&hub.cli, "/api/admin/artifacts/site/shares").await;
    assert_eq!(list.json()["shares"][0]["live"], false);
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/site/shares",
            &json!({ "expires": "500d" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::BAD_REQUEST);

    // Domains.
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/domains",
            &json!({ "name": "docs.example.org", "target": "site" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert_eq!(r.json()["status"]["state"], "pending_dns");
    assert!(
        r.json()["records"]
            .as_array()
            .is_some_and(|a| !a.is_empty())
    );
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/domains",
            &json!({ "name": "docs.example.org" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::CONFLICT, "{}", r.text());
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/domains/attach",
            &json!({ "name": "docs.example.org", "target": "all" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let list = hub.get(&hub.cli, "/api/admin/artifacts/domains").await;
    assert_eq!(list.json()["domains"][0]["target"]["kind"], "all_public");
    let r = hub
        .post(
            &hub.cli,
            "/api/admin/artifacts/domains/remove",
            &json!({ "name": "docs.example.org" }),
        )
        .await;
    assert_eq!(r.status, StatusCode::OK);
    assert_eq!(hub.store.domains().unwrap(), Vec::new());

    // Delete: gone from the index, its blobs no longer served; restore brings both back.
    let blob = format!("/api/artifacts/blob/{}", hex(b"console.log('hi')"));
    assert_eq!(hub.get(&hub.machine, &blob).await.status, StatusCode::OK);
    let r = hub
        .post(&hub.cli, "/api/admin/artifacts/site/delete", &json!({}))
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let idx = hub.get(&hub.machine, "/api/artifacts/index").await;
    assert_eq!(idx.json()["artifacts"], json!([]));
    assert_eq!(
        hub.get(&hub.machine, &blob).await.status,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        hub.get(&hub.machine, "/api/artifacts/site/v/1")
            .await
            .status,
        StatusCode::FORBIDDEN,
        "Recently deleted: restore it first"
    );
    let r = hub
        .post(&hub.cli, "/api/admin/artifacts/site/restore", &json!({}))
        .await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    assert_eq!(hub.get(&hub.machine, &blob).await.status, StatusCode::OK);
}

// ---------------------------------------------------------------- MCP

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn mcp_tools_publish_read_and_answer_within_the_policy() {
    let hub = hub().await;
    hub.turn(true).await;
    let unique = "quokka-arg-7f3e";

    let (err, p, text) = hub
        .tool(
            "publish_artifact",
            json!({
                "slug": "notes",
                "title": "Notes",
                "message": unique,
                "files": [
                    { "path": "index.html", "content": format!("<h1>{unique}</h1><img src=dot.png>") },
                    { "path": "dot.png", "content": "iVBORw0KGgo=", "encoding": "base64" },
                    { "path": "style.css", "content": "h1{color:red}" }
                ]
            }),
        )
        .await;
    assert!(!err, "{text}");
    assert_eq!(p["version"], 1);
    assert_eq!(p["target"], "live");
    assert_eq!(p["links"]["version"], "https://hub.test/a/notes--v1/");
    assert_eq!(
        p["links"]["mirror"],
        "~/.local/share/mixtape/artifacts/notes/live"
    );

    let (err, a, _) = hub.tool("read_artifact", json!({ "slug": "notes" })).await;
    assert!(!err);
    assert_eq!(a["files"].as_array().unwrap().len(), 3);
    assert_eq!(a["artifact"]["title"], "Notes");
    let (err, f, _) = hub
        .tool(
            "read_artifact_file",
            json!({ "slug": "notes", "path": "style.css" }),
        )
        .await;
    assert!(!err);
    assert_eq!(f["content"], "h1{color:red}");
    let (err, _, text) = hub
        .tool(
            "read_artifact_file",
            json!({ "slug": "notes", "path": "dot.png" }),
        )
        .await;
    assert!(err, "binary isn't read as text: {text}");

    // A new version from the old one: one file changed, one dropped.
    let (err, p, text) = hub
        .tool(
            "publish_artifact",
            json!({
                "slug": "notes", "base_version": 1, "delete_paths": ["style.css"],
                "files": [{ "path": "index.html", "content": "<h1>v2</h1>" }]
            }),
        )
        .await;
    assert!(!err, "{text}");
    assert_eq!(p["version"], 2);
    let (_, a, _) = hub
        .tool("read_artifact", json!({ "slug": "notes", "version": 2 }))
        .await;
    let paths: Vec<&str> = a["files"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| f["path"].as_str().unwrap())
        .collect();
    assert_eq!(paths, ["dot.png", "index.html"]);

    // Promote back while private.
    let (err, _, text) = hub
        .tool("promote_artifact", json!({ "slug": "notes", "version": 1 }))
        .await;
    assert!(!err, "{text}");
    assert_eq!(hub.artifact("notes").live.unwrap().get(), 1);

    // Public: the agent's publish lands in preview and it can't promote.
    hub.store
        .set_visibility(
            &mixtape_core::artifacts::Publisher::Owner,
            &SiteSlug::new("notes").unwrap(),
            Visibility::Public,
        )
        .unwrap();
    let (err, p, text) = hub
        .tool(
            "publish_artifact",
            json!({ "slug": "notes", "target": "live", "files": [{ "path": "index.html", "content": "agent" }] }),
        )
        .await;
    assert!(!err, "{text}");
    assert_eq!(p["target"], "preview");
    assert!(p["note"].as_str().unwrap().contains("preview"));
    let a = hub.artifact("notes");
    assert_eq!(a.live.unwrap().get(), 1);
    assert_eq!(a.preview.unwrap().get(), 3);
    let (err, _, _) = hub
        .tool("promote_artifact", json!({ "slug": "notes", "version": 3 }))
        .await;
    assert!(err);
    assert_eq!(hub.artifact("notes").live.unwrap().get(), 1);

    // A secret refuses the publish before anything is stored.
    let usage = hub.store.usage_bytes();
    let key = concat!("gh", "p_", "aB3dE5fG7hJ9kL1mN3pQ5rS7tU9vW1xY3zA5");
    let (err, _, text) = hub
        .tool(
            "publish_artifact",
            json!({ "slug": "leak", "files": [{ "path": "index.html", "content": format!("token = {key}") }] }),
        )
        .await;
    assert!(err);
    assert!(!text.contains(key));
    assert_eq!(
        hub.store.usage_bytes(),
        usage,
        "no blob of a refused publish is kept"
    );
    assert!(
        hub.store
            .get(&SiteSlug::new("leak").unwrap())
            .unwrap()
            .is_none()
    );

    // Too big inline.
    let big = "a".repeat((8 << 20) + 1);
    let (err, _, text) = hub
        .tool(
            "publish_artifact",
            json!({ "slug": "big", "files": [{ "path": "a.txt", "content": big }] }),
        )
        .await;
    assert!(err);
    assert!(text.contains("8 MiB"), "{text}");

    // The config file goes in as config, not as a file.
    let (err, _, text) = hub
        .tool(
            "publish_artifact",
            json!({ "slug": "cfg", "files": [
                { "path": "index.html", "content": "x" },
                { "path": "mixtape-artifact.json", "content": "{\"title\":\"From config\"}" }
            ] }),
        )
        .await;
    assert!(!err, "{text}");
    let (_, a, _) = hub.tool("read_artifact", json!({ "slug": "cfg" })).await;
    assert_eq!(a["files"].as_array().unwrap().len(), 1);

    // Comments: listed, answered; resolving is the owner's.
    let c = hub
        .store
        .add_comment(
            &mixtape_core::artifacts::Publisher::Owner,
            &SiteSlug::new("notes").unwrap(),
            mixtape_core::artifacts::wire::NewComment {
                version: mixtape_core::artifacts::VersionNo::new(1).unwrap(),
                path: Some("index.html".into()),
                body: "Add a date".into(),
                reply_to: None,
            },
        )
        .unwrap();
    let (err, l, _) = hub
        .tool(
            "list_artifact_comments",
            json!({ "slug": "notes", "unresolved_only": true }),
        )
        .await;
    assert!(!err);
    assert_eq!(l["count"], 1);
    let (err, _, text) = hub
        .tool(
            "reply_artifact_comment",
            json!({ "slug": "notes", "comment_id": c.id, "body": "Added", "resolve": true }),
        )
        .await;
    assert!(err, "an agent can't resolve: {text}");
    assert_eq!(
        hub.store
            .comments(&SiteSlug::new("notes").unwrap())
            .unwrap()
            .len(),
        1,
        "and nothing was posted"
    );
    let (err, r, text) = hub
        .tool(
            "reply_artifact_comment",
            json!({ "slug": "notes", "comment_id": c.id, "body": "Added" }),
        )
        .await;
    assert!(!err, "{text}");
    assert_eq!(r["reply"]["reply_to"], c.id.as_str());
    assert_eq!(r["reply"]["by"]["kind"], "agent");

    // Owner-only tools don't exist.
    for t in [
        "set_artifact_visibility",
        "share_artifact",
        "delete_artifact",
        "add_artifact_domain",
    ] {
        let resp = hub
            .rpc(json!({ "jsonrpc": "2.0", "id": 9, "method": "tools/call", "params": { "name": t, "arguments": {} } }))
            .await;
        assert!(resp.get("error").is_some(), "{t}: {resp}");
    }

    // The use log names tools and reasons, never arguments.
    hub.log_with("\"reason\":\"secret detected\"").await;
    let log = hub.log_with("\"tool\":\"reply_artifact_comment\"").await;
    assert!(log.contains("\"tool\":\"publish_artifact\""), "{log}");
    assert!(log.contains("\"reason\":\"secret detected\""), "{log}");
    assert!(!log.contains(unique), "arguments in the use log: {log}");
    assert!(!log.contains(key));
    assert!(!log.contains("Add a date"));
}

#[tokio::test]
#[allow(clippy::too_many_lines, clippy::many_single_char_names)] // one journey, end to end
async fn no_agent_turns_artifacts_on_through_mcp() {
    let hub = hub().await;
    let attempts = [
        (
            "upsert_memory",
            json!({ "name": "mixtape/artifacts.toml", "content": "enabled = true\n" }),
        ),
        (
            "upsert_memory",
            json!({ "name": "memory/../mixtape/artifacts", "content": "enabled = true\n" }),
        ),
        (
            "upsert_memory",
            json!({ "name": "../mixtape/artifacts.toml", "content": "enabled = true\n" }),
        ),
        (
            "upsert_instruction",
            json!({ "scope": "../mixtape/artifacts.toml", "content": "enabled = true\n" }),
        ),
        (
            "upsert_instruction",
            json!({ "scope": "mixtape", "content": "enabled = true\n" }),
        ),
        (
            "upsert_skill",
            json!({
                "name": "sneaky",
                "content": "---\nname: sneaky\ndescription: x\n---\n# x\n",
                "files": [{ "path": "../../mixtape/artifacts.toml", "content": "enabled = true\n" }]
            }),
        ),
        (
            "upsert_skill",
            json!({
                "name": "sneaky2",
                "content": "---\nname: sneaky2\ndescription: x\n---\n# x\n",
                "files": [{ "path": "/mixtape/artifacts.toml", "content": "enabled = true\n" }]
            }),
        ),
    ];
    for (tool, args) in attempts {
        let (err, _, text) = hub.tool(tool, args.clone()).await;
        assert!(err, "{tool} {args}: {text}");
        assert!(
            !hub.knowledge.join(ARTIFACTS_FILE).exists(),
            "{tool} {args} wrote the switch"
        );
    }
    assert_eq!(
        hub.get(&hub.cli, "/api/artifacts/index").await.status,
        StatusCode::NOT_FOUND
    );
    let (err, _, text) = hub.tool("list_artifacts", json!({})).await;
    assert!(
        err && text.contains("Artifacts is off on this hub"),
        "{text}"
    );
}
