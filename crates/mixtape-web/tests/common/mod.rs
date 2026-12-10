//! Helpers shared by the HTTP integration tests.

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Method, Request, StatusCode, header};
use mixtape_core::kernel::Slug;
use mixtape_fs::{Project, Sources};
use mixtape_web::{AppState, Writer};
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

use crate::serve;

pub const ORIGIN: &str = "https://hub.test";
pub const LOGIN: &str = "owner@github";
pub const MACHINE: &str = "test-hub";

pub fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

pub fn executable(path: &Path) {
    fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
}

pub fn git(dir: &Path, args: &[&str]) -> String {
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
    String::from_utf8_lossy(&out.stdout).into_owned()
}

pub fn git_trim(dir: &Path, args: &[&str]) -> String {
    git(dir, args).trim().to_owned()
}

/// Initializes a git repo on `main` with `files` in a single commit.
pub fn init_repo(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "-q", "-b", "main"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.invalid"]);
    git(dir, &["config", "commit.gpgsign", "false"]);
    for (rel, text) in files {
        write(&dir.join(rel), text);
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "start"]);
}

pub fn commits(dir: &Path) -> usize {
    git_trim(dir, &["rev-list", "--count", "HEAD"])
        .parse()
        .unwrap()
}

pub fn last_subject(dir: &Path) -> String {
    git_trim(dir, &["log", "-1", "--format=%s"])
}

pub fn urlencode(s: &str) -> String {
    s.bytes()
        .map(|b| match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => {
                (b as char).to_string()
            }
            _ => format!("%{b:02X}"),
        })
        .collect()
}

pub fn form_encode(fields: &[(&str, &str)]) -> String {
    fields
        .iter()
        .map(|(k, v)| format!("{k}={}", urlencode(v)))
        .collect::<Vec<_>>()
        .join("&")
}

pub fn form_encode_csrf(csrf: &str, fields: &[(&str, &str)]) -> String {
    let mut all = Vec::with_capacity(fields.len() + 1);
    all.push(("csrf", csrf));
    all.extend_from_slice(fields);
    form_encode(&all)
}

pub fn hex_of(bytes: &[u8]) -> String {
    bytes.iter().fold(String::new(), |mut out, x| {
        use std::fmt::Write as _;
        let _ = write!(out, "{x:02x}");
        out
    })
}

pub fn sha256_hex(bytes: &[u8]) -> String {
    hex_of(&Sha256::digest(bytes))
}

pub fn unescape_html(text: &str) -> String {
    text.replace("&#39;", "'")
        .replace("&quot;", "\"")
        .replace("&#34;", "\"")
}

/// Reads the `value="…"` attribute of a hidden input named `name`.
pub fn hidden(page: &str, name: &str) -> String {
    let needle = format!("name=\"{name}\" value=\"");
    let after = page
        .split_once(&needle)
        .unwrap_or_else(|| panic!("missing {needle} in:\n{page}"))
        .1;
    after.split_once('"').unwrap().0.to_owned()
}

fn rev(repo: &Path, what: &str) -> String {
    git_trim(repo, &["rev-parse", what])
}

/// Makes `state` (a hub's state folder, before its `Writer` opens) hold update 1, pinning
/// Knowledge's current commit, and a client on `machine` that reports applying it: what
/// the hub sees once mxtp on its own machine has applied everything.
pub fn applied_update(state: &Path, knowledge: &Path, origin: &str, machine: &str) {
    let manifest = serde_json::json!({
        "format": 1,
        "number": 1,
        "created": 0,
        "hub": origin,
        "sources": [{
            "id": { "kind": "knowledge" },
            "remote": "unused",
            "commit": rev(knowledge, "HEAD"),
            "tree": rev(knowledge, "HEAD^{tree}"),
        }],
        "owner_keys": [],
    });
    let release = serde_json::json!({
        "number": 1,
        "manifest": mixtape_signer::b64url(&serde_json::to_vec(&manifest).unwrap()),
        "signature": {
            "credential_id": "x",
            "authenticator_data": "x",
            "client_data_json": "x",
            "signature": "x",
        },
    });
    fs::create_dir_all(state.join("releases")).unwrap();
    for dir in [state.to_path_buf(), state.join("releases")] {
        fs::set_permissions(&dir, fs::Permissions::from_mode(0o700)).unwrap();
    }
    fs::write(
        state.join("releases/00000001.json"),
        serde_json::to_vec(&release).unwrap(),
    )
    .unwrap();
    let clients = serde_json::json!([{
        "id": "c1",
        "machine": machine,
        "user": "me",
        "token_hash": "0",
        "paired": 0,
        "last_seen": 0,
        "report": { "release": 1, "at": 0, "harnesses": [], "problems": [] },
    }]);
    fs::write(
        state.join("clients.json"),
        serde_json::to_vec(&clients).unwrap(),
    )
    .unwrap();
}

/// One HTTP response from the hub's router.
pub struct Res {
    pub status: StatusCode,
    pub headers: HeaderMap,
    pub body: Vec<u8>,
}

impl Res {
    pub fn text(&self) -> String {
        String::from_utf8_lossy(&self.body).into_owned()
    }

    pub fn unescaped(&self) -> String {
        unescape_html(&self.text())
    }

    pub fn json(&self) -> Value {
        serde_json::from_slice(&self.body).unwrap_or(Value::Null)
    }

    pub fn header(&self, name: &str) -> String {
        self.headers
            .get(name)
            .map_or_else(String::new, |v| v.to_str().unwrap().to_owned())
    }

    pub fn location(&self) -> String {
        self.header(header::LOCATION.as_str())
    }

    pub fn location_opt(&self) -> Option<String> {
        self.headers
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok())
            .map(ToOwned::to_owned)
    }

    pub fn is_json(&self) -> bool {
        self.header(header::CONTENT_TYPE.as_str())
            .contains("application/json")
    }

    pub fn tuple(&self) -> (StatusCode, String, String) {
        (self.status, self.location(), self.text())
    }

    pub fn tuple_unescaped(&self) -> (StatusCode, String, String) {
        (self.status, self.location(), self.unescaped())
    }
}

pub async fn send(app: &axum::Router, req: Request<Body>) -> Res {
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

/// Builds a bearer-authenticated (or unauthenticated) request as the Tailscale owner.
pub fn bearer_req(
    method: Method,
    path: &str,
    token: Option<&str>,
    content_type: Option<&str>,
    body: Vec<u8>,
) -> Request<Body> {
    let mut b = Request::builder()
        .method(method)
        .uri(path)
        .header("tailscale-user-login", LOGIN);
    if let Some(ct) = content_type {
        b = b.header(header::CONTENT_TYPE, ct);
    }
    if let Some(t) = token {
        b = b.header(header::AUTHORIZATION, format!("Bearer {t}"));
    }
    b.body(Body::from(body)).unwrap()
}

/// Mints a gateway token (`atg_…`) through `/api/gateway/token` using a paired client token.
pub async fn mint_gateway_token(app: &axum::Router, client_token: &str) -> String {
    let req = bearer_req(
        Method::POST,
        "/api/gateway/token",
        Some(client_token),
        None,
        Vec::new(),
    );
    let r = send(app, req).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    let token = r.json()["token"].as_str().unwrap().to_owned();
    assert!(token.starts_with("atg_"), "{token}");
    token
}

/// Calls `/gateway/mixtape` with a JSON-RPC payload and returns the parsed JSON response.
pub async fn mcp_rpc(app: &axum::Router, gateway_token: &str, payload: Value) -> Value {
    let req = bearer_req(
        Method::POST,
        "/gateway/mixtape",
        Some(gateway_token),
        Some("application/json"),
        payload.to_string().into_bytes(),
    );
    let r = send(app, req).await;
    assert_eq!(r.status, StatusCode::OK, "{}", r.text());
    serde_json::from_slice(&r.body).unwrap()
}

/// Calls a tool on `/gateway/mixtape` and returns `(is_error, parsed_json, raw_text)`.
pub async fn mcp_tool(
    app: &axum::Router,
    gateway_token: &str,
    name: &str,
    arguments: Value,
) -> (bool, Value, String) {
    let resp = mcp_rpc(
        app,
        gateway_token,
        json!({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": {
                "name": name,
                "arguments": arguments,
            }
        }),
    )
    .await;
    assert!(resp.get("error").is_none(), "unexpected RPC error: {resp}");
    let result = &resp["result"];
    let is_error = result["isError"].as_bool().unwrap_or(false);
    let text = result["content"][0]["text"]
        .as_str()
        .expect("text content")
        .to_owned();
    let parsed = serde_json::from_str(&text).unwrap_or(Value::Null);
    (is_error, parsed, text)
}

/// A real temporary hub (temp home, git Knowledge repo, state dir, `AppState`, router, and
/// signed-in owner session) shared by the integration tests.
pub struct TestHub {
    pub tmp: tempfile::TempDir,
    pub home: PathBuf,
    pub knowledge: PathBuf,
    pub state_dir: PathBuf,
    pub state: AppState,
    pub app: axum::Router,
    pub origin: String,
    pub login: String,
    /// Formatted `Cookie` header value (`__Host-mixtape=<token>`).
    pub cookie: String,
    pub csrf: String,
}

impl TestHub {
    /// Starts a builder with a canonicalized temp dir, git-initialized Knowledge repo
    /// containing `AGENTS.md`, a 30-minute first-run window, and a signed-in owner session.
    pub fn builder() -> HubBuilder {
        HubBuilder::new()
    }

    pub fn req_get(&self, path: &str) -> Request<Body> {
        self.req_get_as(path, true)
    }

    pub fn req_get_as(&self, path: &str, signed_in: bool) -> Request<Body> {
        let mut req = Request::get(path).header("tailscale-user-login", &self.login);
        if signed_in {
            req = req.header(header::COOKIE, &self.cookie);
        }
        req.body(Body::empty()).unwrap()
    }

    pub fn req_form(&self, path: &str, fields: &[(&str, &str)]) -> Request<Body> {
        self.req_form_opts(path, fields, true, Some(&self.csrf), false)
    }

    pub fn req_form_raw(
        &self,
        path: &str,
        fields: &[(&str, &str)],
        signed_in: bool,
    ) -> Request<Body> {
        self.req_form_opts(path, fields, signed_in, None, false)
    }

    /// Builds a form POST. If `csrf` is `Some(t)`, prepends `csrf=t` before `fields`.
    pub fn req_form_opts(
        &self,
        path: &str,
        fields: &[(&str, &str)],
        signed_in: bool,
        csrf: Option<&str>,
        accept_json: bool,
    ) -> Request<Body> {
        let body = match csrf {
            Some(c) => form_encode_csrf(c, fields),
            None => form_encode(fields),
        };
        let mut req = Request::post(path)
            .header("tailscale-user-login", &self.login)
            .header(header::ORIGIN, &self.origin)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
        if signed_in {
            req = req.header(header::COOKIE, &self.cookie);
        }
        if accept_json {
            req = req.header(header::ACCEPT, "application/json");
        }
        req.body(Body::from(body)).unwrap()
    }

    pub async fn send(&self, req: Request<Body>) -> Res {
        send(&self.app, req).await
    }

    pub async fn get(&self, path: &str) -> Res {
        self.send(self.req_get(path)).await
    }

    pub async fn get_as(&self, path: &str, signed_in: bool) -> Res {
        self.send(self.req_get_as(path, signed_in)).await
    }

    pub async fn get_text(&self, path: &str) -> String {
        let r = self.get(path).await;
        assert_eq!(r.status, StatusCode::OK, "{path}: {}", r.text());
        r.text()
    }

    pub async fn get_unescaped(&self, path: &str) -> String {
        let r = self.get(path).await;
        assert_eq!(r.status, StatusCode::OK, "{path}: {}", r.text());
        r.unescaped()
    }

    pub async fn post(&self, path: &str, fields: &[(&str, &str)]) -> Res {
        self.send(self.req_form(path, fields)).await
    }

    pub async fn post_as(&self, path: &str, fields: &[(&str, &str)], signed_in: bool) -> Res {
        self.send(self.req_form_opts(path, fields, signed_in, Some(&self.csrf), false))
            .await
    }

    pub async fn mint_gateway_token(&self, client_token: &str) -> String {
        mint_gateway_token(&self.app, client_token).await
    }
}

pub struct HubBuilder {
    tmp: tempfile::TempDir,
    home: PathBuf,
    knowledge: PathBuf,
    state_dir: PathBuf,
    public_skills: Option<PathBuf>,
    projects: Vec<Project>,
    origin: String,
    login: String,
    machine: String,
    peers: Vec<String>,
    first_run: Duration,
    read_only: bool,
    knowledge_git_initialized: bool,
}

impl HubBuilder {
    fn new() -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().canonicalize().unwrap();
        let knowledge = home.join("Knowledge");
        let state_dir = home.join("state");
        Self {
            tmp,
            home,
            knowledge,
            state_dir,
            public_skills: None,
            projects: Vec::new(),
            origin: ORIGIN.to_owned(),
            login: LOGIN.to_owned(),
            machine: MACHINE.to_owned(),
            peers: Vec::new(),
            first_run: Duration::from_mins(30),
            read_only: false,
            knowledge_git_initialized: false,
        }
    }

    pub fn home(&self) -> &Path {
        &self.home
    }

    pub fn knowledge(&self) -> &Path {
        &self.knowledge
    }

    pub fn state_dir(&self) -> &Path {
        &self.state_dir
    }

    pub fn origin(mut self, origin: &str) -> Self {
        origin.clone_into(&mut self.origin);
        self
    }

    pub fn machine(mut self, machine: &str) -> Self {
        machine.clone_into(&mut self.machine);
        self
    }

    pub fn peers(mut self, peers: &[&str]) -> Self {
        self.peers = peers.iter().map(|s| (*s).to_owned()).collect();
        self
    }

    pub fn first_run(mut self, d: Duration) -> Self {
        self.first_run = d;
        self
    }

    pub fn read_only(mut self) -> Self {
        self.read_only = true;
        self
    }

    /// Initializes the Knowledge git repo with `files` (adds a default `AGENTS.md` only if
    /// `files` doesn't include one).
    pub fn knowledge_repo(mut self, files: &[(&str, &str)]) -> Self {
        let has_agents = files.iter().any(|(k, _)| *k == "AGENTS.md");
        let mut all = Vec::with_capacity(files.len() + usize::from(!has_agents));
        if !has_agents {
            all.push(("AGENTS.md", "# Rules\n"));
        }
        all.extend_from_slice(files);
        init_repo(&self.knowledge, &all);
        self.knowledge_git_initialized = true;
        self
    }

    /// Adds a project git repo at `home/Projects/<slug>` with `files`.
    pub fn project(mut self, slug: &str, files: &[(&str, &str)]) -> Self {
        let dir = self.home.join("Projects").join(slug);
        init_repo(&dir, files);
        self.projects.push(Project {
            name: Slug::new(slug).unwrap(),
            root: dir,
        });
        self
    }

    /// Registers a project whose repo is already set up at `dir`.
    pub fn project_at(mut self, slug: &str, dir: PathBuf) -> Self {
        self.projects.push(Project {
            name: Slug::new(slug).unwrap(),
            root: dir,
        });
        self
    }

    /// Adds a public skills git repo at `home/Skills` with `files`.
    pub fn public_skills(mut self, files: &[(&str, &str)]) -> Self {
        let dir = self.home.join("Skills");
        init_repo(&dir, files);
        self.public_skills = Some(dir);
        self
    }

    /// Writes `state/settings.json` with 0700 state dir permissions.
    pub fn settings(self, json: &Value) -> Self {
        fs::create_dir_all(&self.state_dir).unwrap();
        fs::set_permissions(&self.state_dir, fs::Permissions::from_mode(0o700)).unwrap();
        fs::write(self.state_dir.join("settings.json"), json.to_string()).unwrap();
        self
    }

    /// Seeds update 1 + client report for `self.machine` in `state_dir`.
    pub fn applied_update(mut self) -> Self {
        if !self.knowledge_git_initialized {
            init_repo(&self.knowledge, &[("AGENTS.md", "# Rules\n")]);
            self.knowledge_git_initialized = true;
        }
        applied_update(
            &self.state_dir,
            &self.knowledge,
            &self.origin,
            &self.machine,
        );
        self
    }

    /// Finishes building with default `Writer` and `AppState`.
    pub fn build(self) -> TestHub {
        self.build_with(|_, _| {}, |s| s)
    }

    /// Finishes building, allowing callers to configure `Writer` (with the signed-in session
    /// cookie already minted) and `AppState` (e.g. `.with_artifacts`, `.with_github_stand_in`).
    pub fn build_with(
        self,
        configure_writer: impl FnOnce(&Writer, &str),
        configure_state: impl FnOnce(AppState) -> AppState,
    ) -> TestHub {
        if !self.knowledge_git_initialized && !self.knowledge.exists() {
            init_repo(&self.knowledge, &[("AGENTS.md", "# Rules\n")]);
        }
        let sources = Sources {
            home: self.home.clone(),
            knowledge: self.knowledge.clone(),
            public_skills: self.public_skills,
            projects: self.projects,
        };
        let (writer, cookie, csrf) = if self.read_only {
            (None, String::new(), String::new())
        } else {
            fs::create_dir_all(&self.state_dir).unwrap();
            fs::set_permissions(&self.state_dir, fs::Permissions::from_mode(0o700)).unwrap();
            let writer = Writer::open(&self.origin, &self.state_dir, self.first_run).unwrap();
            let (cookie, csrf) = writer.test_session();
            configure_writer(&writer, &cookie);
            (Some(writer), cookie, csrf)
        };
        let state = configure_state(AppState::new(sources, &self.machine, self.peers, writer));
        let app = serve::hub(state.clone(), &self.login);
        TestHub {
            tmp: self.tmp,
            home: self.home,
            knowledge: self.knowledge,
            state_dir: self.state_dir,
            state,
            app,
            origin: self.origin,
            login: self.login,
            cookie,
            csrf,
        }
    }
}
