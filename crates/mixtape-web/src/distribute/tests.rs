//! Shared test harness (`SendHub`, key/assertion builders, and request helpers) and
//! test submodules for [`crate::distribute`].

mod api;
mod check;
mod pair;
mod send;
mod trees;
mod trust;

use std::path::{Path, PathBuf};

use axum::body::Body;
use axum::http::{HeaderMap, Request, StatusCode, header};
use mixtape_core::release::Manifest;
use sha2::{Digest, Sha256};

pub(crate) use crate::test_repo::{LOGIN, ORIGIN, call, git_trim as git};

#[test]
fn base64url_round_trips() {
    for bytes in [&b""[..], b"a", b"ab", b"abc", b"\xff\x00\x10hello"] {
        assert_eq!(
            super::decode_b64(&mixtape_signer::b64url(bytes)).unwrap(),
            bytes
        );
    }
    assert!(super::decode_b64("not base64!").is_none());
}

/// A hub with no passkey, for the client API.
fn pairing_hub() -> (tempfile::TempDir, PathBuf, axum::Router) {
    let (tmp, state, app) = crate::test_repo::empty_hub(&["laptop"], false);
    let state_dir = state.writer.as_ref().unwrap().state_dir.clone();
    (tmp, state_dir, app)
}

fn pair_request(code: &str) -> Request<Body> {
    let body = serde_json::json!({
        "code": code, "hub": "https://hub.test", "machine": "laptop", "user": "me"
    });
    crate::test_repo::bearer_json("POST", "/api/pair", None, Some(body.to_string()))
}

fn pairing_file(state: &Path) -> serde_json::Value {
    let text = std::fs::read_to_string(state.join(mixtape_signer::setup::PAIRING_CODES)).unwrap();
    serde_json::from_str(&text).unwrap()
}

fn sha256_hex(text: &str) -> String {
    Sha256::digest(text.as_bytes())
        .iter()
        .fold(String::new(), |mut out, b| {
            use std::fmt::Write as _;
            let _ = write!(out, "{b:02x}");
            out
        })
}

fn fresh_code(state: &Path) -> String {
    mixtape_signer::setup::issue_pairing(state, std::time::Duration::from_mins(15)).unwrap()
}

/// A repo with one commit, pushed to a local bare remote it tracks.
fn pushed_repo(home: &Path, name: &str) -> PathBuf {
    let dir = home.join(name);
    crate::test_repo::init_repo(&dir, &[("AGENTS.md", "# Rules\n")]);
    let bare = home.join(format!("{name}.git"));
    git(home, &["init", "-q", "--bare", bare.to_str().unwrap()]);
    git(&dir, &["remote", "add", "origin", bare.to_str().unwrap()]);
    git(&dir, &["push", "-q", "-u", "origin", "main"]);
    dir
}

fn commit(dir: &Path, file: &str) {
    std::fs::write(dir.join(file), file).unwrap();
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", file]);
}

/// A passkey, as an authenticator holds it.
fn key_from(seed: u8) -> p256::ecdsa::SigningKey {
    p256::ecdsa::SigningKey::from_slice(&[seed; 32]).unwrap()
}

/// The owner's passkey.
pub(crate) fn owner_key() -> p256::ecdsa::SigningKey {
    key_from(7)
}

pub(crate) const CRED_ID: &[u8] = &[1, 2, 3, 4];

/// Writes the hub's passkey store with these keys: (name, seed, credential id).
pub(crate) fn write_keys(state: &Path, keys: &[(&str, u8, &[u8])]) {
    let b64 = mixtape_signer::b64url;
    let entries: Vec<String> = keys
        .iter()
        .map(|(name, seed, cred)| {
            let point = key_from(*seed).verifying_key().to_sec1_point(false);
            let raw = point.as_bytes();
            let passkey = format!(
                r#"{{"cred":{{"cred_id":"{}","cred":{{"type_":"ES256","key":{{"EC_EC2":{{"curve":"SECP256R1","x":"{}","y":"{}"}}}}}},"counter":0,"transports":null,"user_verified":true,"backup_eligible":false,"backup_state":false,"registration_policy":"required","extensions":{{"cred_protect":"NotRequested","hmac_create_secret":"NotRequested","appid":"NotRequested","cred_props":"NotRequested"}},"attestation":{{"data":"None","metadata":"None"}},"attestation_format":"none"}}}}"#,
                b64(cred),
                b64(&raw[1..33]),
                b64(&raw[33..65])
            );
            format!(r#"{{"name":"{name}","added":0,"last_used":null,"passkey":{passkey}}}"#)
        })
        .collect();
    let store = format!(
        r#"{{"user_id":"00000000-0000-4000-8000-000000000001","keys":[{}]}}"#,
        entries.join(",")
    );
    std::fs::create_dir_all(state).unwrap();
    std::fs::write(state.join("passkeys.json"), store).unwrap();
}

/// Writes the hub's passkey store with the owner's one key, named Laptop.
fn enrol(state: &Path) {
    write_keys(state, &[("Laptop", 7, CRED_ID)]);
}

/// Signs `challenge` for pending update `pending` with the given key `(seed, cred_id)`
/// exactly as a browser's passkey prompt would, its signature counter going up with
/// each tap as a hardware key's does (the hub refuses one that goes backwards).
pub(crate) fn assertion_with(seed: u8, cred_id: &[u8], challenge: &[u8], pending: &str) -> String {
    use p256::ecdsa::signature::Signer as _;
    static COUNTER: std::sync::atomic::AtomicU32 = std::sync::atomic::AtomicU32::new(1);
    let b64 = mixtape_signer::b64url;
    let mut auth_data = Sha256::digest(b"hub.test").to_vec();
    auth_data.push(0x05);
    let count = COUNTER.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
    auth_data.extend_from_slice(&count.to_be_bytes());
    let client = format!(
        r#"{{"type":"webauthn.get","challenge":"{}","origin":"{ORIGIN}"}}"#,
        b64(challenge)
    );
    let mut message = auth_data.clone();
    message.extend_from_slice(&Sha256::digest(client.as_bytes()));
    let sig: p256::ecdsa::Signature = key_from(seed).sign(&message);
    format!(
        r#"{{"next":"/memory/fact?saved=abc&sent=1","pending":"{pending}","credential":{{"credential_id":"{}","authenticator_data":"{}","client_data_json":"{}","signature":"{}"}}}}"#,
        b64(cred_id),
        b64(&auth_data),
        b64(client.as_bytes()),
        b64(sig.to_der().as_bytes())
    )
}

/// Signs `challenge` for pending update `pending` with the owner's primary passkey.
pub(crate) fn assertion(challenge: &[u8], pending: &str) -> String {
    assertion_with(7, CRED_ID, challenge, pending)
}

pub(crate) struct SendHub {
    _tmp: tempfile::TempDir,
    pub(crate) home: PathBuf,
    pub(crate) knowledge: PathBuf,
    public: PathBuf,
    pub(crate) state: crate::AppState,
    pub(crate) app: axum::Router,
    pub(crate) cookie: String,
    pub(crate) csrf: String,
}

impl SendHub {
    pub(crate) fn new() -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().to_path_buf();
        let knowledge = pushed_repo(&home, "Knowledge");
        let public = pushed_repo(&home, "skills");
        let shop = pushed_repo(&home, "shop");
        let state_dir = home.join("state");
        enrol(&state_dir);
        // One mxtp build to hand out, or the page offers no install command.
        std::fs::create_dir_all(state_dir.join("dist")).unwrap();
        std::fs::write(state_dir.join("dist/mxtp-linux-x86_64"), b"build").unwrap();
        let writer = crate::Writer::open(ORIGIN, &state_dir, std::time::Duration::ZERO).unwrap();
        let cookie = writer.auth.sign_in("test-key", None);
        let mut h = HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={cookie}", crate::auth::COOKIE).parse().unwrap(),
        );
        let csrf = writer.auth.session(&h).unwrap().csrf;
        let sources = mixtape_fs::Sources {
            home: home.clone(),
            knowledge: knowledge.clone(),
            public_skills: Some(public.clone()),
            projects: vec![mixtape_fs::Project {
                name: mixtape_core::kernel::Slug::new("shop").unwrap(),
                root: shop,
            }],
        };
        let state = crate::AppState::new(sources, "hub", Vec::new(), Some(writer));
        let app = crate::test_router(state.clone(), &[LOGIN]);
        Self {
            _tmp: tmp,
            home,
            knowledge,
            public,
            state,
            app,
            cookie,
            csrf,
        }
    }

    pub(crate) fn post(&self, path: &str, body: &str, signed_in: bool) -> Request<Body> {
        let mut r = Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/json")
            .header("x-mixtape-csrf", &self.csrf);
        if signed_in {
            r = r.header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, self.cookie),
            );
        }
        r.body(Body::from(body.to_owned())).unwrap()
    }

    pub(crate) fn get(&self, path: &str) -> Request<Body> {
        Request::get(path)
            .header("tailscale-user-login", LOGIN)
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, self.cookie),
            )
            .body(Body::empty())
            .unwrap()
    }

    pub(crate) fn writer(&self) -> &crate::Writer {
        self.state.writer.as_deref().unwrap()
    }

    fn pending_bytes(&self, id: &str) -> Vec<u8> {
        self.writer().pending.lock().unwrap()[id].bytes.clone()
    }

    /// Starts a send; `pending` names an update already built.
    pub(crate) async fn start(&self, pending: &str) -> serde_json::Value {
        let body = format!(r#"{{"pending":"{pending}"}}"#);
        let (status, body) = call(&self.app, self.post("/send/start", &body, true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        serde_json::from_str(&body).unwrap()
    }

    /// Signs pending update `id` with a specific passkey `(seed, cred_id)`.
    pub(crate) async fn sign_with(
        &self,
        id: &str,
        seed: u8,
        cred_id: &[u8],
    ) -> (StatusCode, String) {
        let digest: [u8; 32] = Sha256::digest(self.pending_bytes(id)).into();
        call(
            &self.app,
            self.post(
                "/send/finish",
                &assertion_with(seed, cred_id, &digest, id),
                true,
            ),
        )
        .await
    }

    /// Signs pending update `id` with the owner's passkey.
    pub(crate) async fn sign(&self, id: &str) -> (StatusCode, String) {
        self.sign_with(id, 7, CRED_ID).await
    }

    /// Sends everything waiting, looking at the check page first when there is one.
    pub(crate) async fn send_all(&self) {
        let opts = self.start("").await;
        let id = match opts["review"].as_str() {
            Some(href) => {
                let (status, _) = call(&self.app, self.get(href)).await;
                assert_eq!(status, StatusCode::OK);
                let id = href.trim_start_matches("/send/review/").to_owned();
                let opts = self.start(&id).await;
                assert!(opts["challenge"].is_string(), "{opts}");
                id
            }
            None => opts["pending"].as_str().unwrap().to_owned(),
        };
        let (status, body) = self.sign(&id).await;
        assert_eq!(status, StatusCode::OK, "{body}");
    }

    /// The hub restarted: same state folder and repos, a fresh writer.
    pub(crate) fn reopen(self) -> Self {
        let state_dir = self.home.join("state");
        let writer = crate::Writer::open(ORIGIN, &state_dir, std::time::Duration::ZERO).unwrap();
        let sources = mixtape_fs::Sources {
            home: self.home.clone(),
            knowledge: self.knowledge.clone(),
            public_skills: Some(self.public.clone()),
            projects: Vec::new(),
        };
        let state = crate::AppState::new(sources, "hub", Vec::new(), Some(writer));
        let app = crate::test_router(state.clone(), &[LOGIN]);
        Self { state, app, ..self }
    }

    pub(crate) fn latest_manifest(&self) -> Manifest {
        super::decode_manifest(&self.writer().releases.latest().unwrap()).unwrap()
    }

    pub(crate) fn form(&self, path: &str, body: &str) -> Request<Body> {
        crate::test_repo::form_req(path, Some(&self.cookie), body, false)
    }

    pub(crate) fn form_json(&self, path: &str, body: &str) -> Request<Body> {
        crate::test_repo::form_req(path, Some(&self.cookie), body, true)
    }

    pub(crate) fn grant(&self, action: &str) -> String {
        crate::test_repo::grant_for(self.writer(), &self.cookie, action)
    }

    /// Turns background sync on (Resume / Turn on), as the page script does.
    pub(crate) async fn unlock(&self) -> serde_json::Value {
        self.unlock_with("{}").await
    }

    pub(crate) async fn unlock_with(&self, request: &str) -> serde_json::Value {
        let (status, body) = call(&self.app, self.post("/delegation/start", request, true)).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let start: serde_json::Value = serde_json::from_str(&body).unwrap();
        let pending = start["pending"].as_str().unwrap();
        let challenge = super::decode_b64(start["challenge"].as_str().unwrap()).unwrap();
        let (status, body) = call(
            &self.app,
            self.post("/delegation/finish", &assertion(&challenge, pending), true),
        )
        .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        serde_json::from_str(&body).unwrap()
    }

    /// Posts one agent switch for `skill`, as the page script does.
    pub(crate) async fn toggle_skill_agent(
        &self,
        skill: &str,
        agent: &str,
        on: bool,
    ) -> serde_json::Value {
        let body = form_urlencoded::Serializer::new(String::new())
            .append_pair("csrf", &self.csrf)
            .append_pair("agent", agent)
            .append_pair("on", if on { "1" } else { "0" })
            .finish();
        let (st, done) = call(
            &self.app,
            self.form_json(&format!("/skills/private/{skill}/agents"), &body),
        )
        .await;
        assert_eq!(st, StatusCode::OK, "{done}");
        serde_json::from_str(&done).unwrap()
    }
}

/// Adds hook `name` (before Bash runs, running `run.sh`) to the repo and commits it.
fn add_hook(dir: &Path, name: &str, script: &str) {
    let hook = dir.join("hooks").join(name);
    std::fs::create_dir_all(&hook).unwrap();
    std::fs::write(
        hook.join("hook.toml"),
        format!(
            "description = \"Checks {name}\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\n"
        ),
    )
    .unwrap();
    std::fs::write(hook.join("run.sh"), script).unwrap();
    set_exec(&hook.join("run.sh"), true);
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", &format!("Add {name}")]);
}

fn post_form(hub: &SendHub, path: &str, body: String) -> Request<Body> {
    Request::post(path)
        .header("tailscale-user-login", LOGIN)
        .header(header::ORIGIN, ORIGIN)
        .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
        .header(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie),
        )
        .body(Body::from(body))
        .unwrap()
}

/// Marks a file executable or not.
fn set_exec(path: &Path, exec: bool) {
    use std::os::unix::fs::PermissionsExt as _;
    let mode = if exec { 0o755 } else { 0o644 };
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(mode)).unwrap();
}

/// The check page `opts` points at, read as the owner sees it.
async fn review_page(hub: &SendHub, opts: &serde_json::Value) -> (String, String) {
    let href = opts["review"]
        .as_str()
        .unwrap_or_else(|| panic!("a page to look at first: {opts}"));
    let (status, page) = call(&hub.app, hub.get(href)).await;
    assert_eq!(status, StatusCode::OK, "{page}");
    (href.trim_start_matches("/send/review/").to_owned(), page)
}

/// A CLI token, as Settings makes one after a passkey tap (tested in `edit`).
fn mint_cli_token(hub: &SendHub, name: &str) -> String {
    let writer = hub.state.writer.as_ref().unwrap();
    writer.tokens.create(name).unwrap().1
}

fn admin_req(req: axum::http::request::Builder, token: &str) -> axum::http::request::Builder {
    req.header("tailscale-user-login", LOGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
}

fn allow_ids(opts: &serde_json::Value) -> Vec<String> {
    opts["allowCredentials"]
        .as_array()
        .unwrap()
        .iter()
        .map(|c| c["id"].as_str().unwrap().to_owned())
        .collect()
}
