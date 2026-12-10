//! End-to-end HTTP integration tests for Optional Remote MCP over OAuth 2.1 + PKCE
//! (`S256`) + Owner Passkey Consent + Settings → Connected apps (`T-88`).

use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use axum::body::{Body, to_bytes};
use axum::http::{HeaderMap, Method, Request, StatusCode, header};
use base64::Engine as _;
use mixtape_core::kernel::Slug;
use mixtape_fs::{Project, Sources};
use mixtape_web::{Access, AppState, Writer, router};
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};
use tower::ServiceExt as _;

use crate::common::git_trim as git;
use crate::serve;

const ORIGIN: &str = "https://hub.example.test";
const LOGIN: &str = "owner@github";
const REDIRECT_URI: &str = "https://chatgpt.com/connector_platform_oauth_redirect";

fn write(path: &Path, text: &str) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(path, text).unwrap();
}

fn repo(dir: &Path, files: &[(&str, &str)]) {
    fs::create_dir_all(dir).unwrap();
    git(dir, &["init", "-q", "-b", "main"]);
    git(dir, &["config", "user.name", "Test"]);
    git(dir, &["config", "user.email", "test@example.invalid"]);
    git(dir, &["config", "commit.gpgsign", "false"]);
    for (rel, text) in files {
        write(&dir.join(rel), text);
    }
    git(dir, &["add", "-A"]);
    git(dir, &["commit", "-q", "-m", "init"]);
}

fn commits(dir: &Path) -> usize {
    git(dir, &["rev-list", "--count", "HEAD"]).parse().unwrap()
}

fn pkce_pair(seed: &str) -> (String, String) {
    let verifier =
        format!("{seed}-verifier-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ");
    let digest = Sha256::digest(verifier.as_bytes());
    let challenge = base64::engine::general_purpose::URL_SAFE_NO_PAD.encode(digest);
    (verifier, challenge)
}

fn pct(s: &str) -> String {
    form_urlencoded::byte_serialize(s.as_bytes()).collect()
}

fn extract_query_param(location: &str, key: &str) -> Option<String> {
    let query = location.split_once('?')?.1;
    form_urlencoded::parse(query.as_bytes())
        .find(|(k, _)| k == key)
        .map(|(_, v)| v.into_owned())
}

struct OAuthHub {
    tmp: tempfile::TempDir,
    knowledge: PathBuf,
    state_dir: PathBuf,
    app: axum::Router,
    cookie: String,
    csrf: String,
    passkey_only: bool,
}

impl OAuthHub {
    fn new(passkey_only: bool) -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path().to_path_buf();
        let knowledge = home.join("Knowledge");
        repo(
            &knowledge,
            &[
                (
                    "AGENTS.md",
                    "# Global Instructions\nKeep responses concise.\n",
                ),
                (
                    "skills/pdf/SKILL.md",
                    "---\nname: pdf\ndescription: Reads PDFs\n---\n# PDF Skill\nUse pdftotext.\n",
                ),
                (
                    "memory/deploy-note.md",
                    "---\nname: deploy-note\ndescription: Deploy facts\nmetadata:\n  type: reference\n  host: laptop\n---\n# Deploy\nAlways run tests first.\n",
                ),
            ],
        );
        let shop = home.join("Projects/shop");
        repo(&shop, &[("AGENTS.md", "# Shop Rules\n")]);

        let state_dir = home.join("state");
        let writer = Writer::open(ORIGIN, &state_dir, std::time::Duration::ZERO).unwrap();
        let (cookie, csrf) = writer.test_session();

        let sources = Sources {
            home,
            knowledge: knowledge.clone(),
            public_skills: None,
            projects: vec![Project {
                name: Slug::new("shop").unwrap(),
                root: shop,
            }],
        };
        let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
        let app = if passkey_only {
            router(state, Access::passkey_only())
        } else {
            serve::hub(state, LOGIN)
        };
        Self {
            tmp,
            knowledge,
            state_dir,
            app,
            cookie,
            csrf,
            passkey_only,
        }
    }

    fn reopen(&mut self) {
        let home = self.tmp.path().to_path_buf();
        let shop = home.join("Projects/shop");
        let writer = Writer::open(ORIGIN, &self.state_dir, std::time::Duration::ZERO).unwrap();
        let (cookie, csrf) = writer.test_session();
        let sources = Sources {
            home,
            knowledge: self.knowledge.clone(),
            public_skills: None,
            projects: vec![Project {
                name: Slug::new("shop").unwrap(),
                root: shop,
            }],
        };
        let state = AppState::new(sources, "test-hub", Vec::new(), Some(writer));
        self.app = if self.passkey_only {
            router(state, Access::passkey_only())
        } else {
            serve::hub(state, LOGIN)
        };
        self.cookie = cookie;
        self.csrf = csrf;
    }

    async fn send(&self, req: Request<Body>) -> (StatusCode, HeaderMap, String) {
        let res = self.app.clone().oneshot(req).await.unwrap();
        let status = res.status();
        let headers = res.headers().clone();
        let bytes = to_bytes(res.into_body(), 2 * 1024 * 1024).await.unwrap();
        (
            status,
            headers,
            String::from_utf8_lossy(&bytes).into_owned(),
        )
    }

    fn owner_get(&self, path: &str) -> Request<Body> {
        let mut req = Request::get(path).header(header::COOKIE, &self.cookie);
        if !self.passkey_only {
            req = req.header("tailscale-user-login", LOGIN);
        }
        req.body(Body::empty()).unwrap()
    }

    fn owner_post_form(&self, path: &str, body: String) -> Request<Body> {
        let mut req = Request::post(path)
            .header(header::COOKIE, &self.cookie)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded");
        if !self.passkey_only {
            req = req.header("tailscale-user-login", LOGIN);
        }
        req.body(Body::from(body)).unwrap()
    }

    async fn register(&self, name: &str, redirect_uris: &[&str]) -> (StatusCode, Value) {
        let (status, _, body) = self
            .send(
                Request::post("/oauth/register")
                    .header(header::CONTENT_TYPE, "application/json")
                    .body(Body::from(
                        json!({
                            "client_name": name,
                            "redirect_uris": redirect_uris,
                        })
                        .to_string(),
                    ))
                    .unwrap(),
            )
            .await;
        (
            status,
            serde_json::from_str(&body).unwrap_or(Value::String(body)),
        )
    }

    async fn authorize_and_exchange(
        &self,
        client_id: &str,
        redirect_uri: &str,
        requested_scope: &str,
        chosen_scope: &str,
        seed: &str,
    ) -> (String, String, Value) {
        let (verifier, challenge) = pkce_pair(seed);
        let state = format!("st-{seed}");
        let resource = format!("{ORIGIN}/mcp");

        // 1. GET /oauth/authorize as signed-in owner
        let auth_url = format!(
            "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=S256&scope={}&state={}&resource={}",
            pct(client_id),
            pct(redirect_uri),
            pct(&challenge),
            pct(requested_scope),
            pct(&state),
            pct(&resource),
        );
        let (status, headers, html) = self.send(self.owner_get(&auth_url)).await;
        assert_eq!(status, StatusCode::OK, "GET authorize failed: {html}");
        assert!(
            html.contains("Only you can approve this with your Hub passkey"),
            "{html}"
        );
        let csp = headers
            .get(header::CONTENT_SECURITY_POLICY)
            .and_then(|v| v.to_str().ok())
            .unwrap_or_default();
        assert!(
            csp.contains("form-action 'self' https://chatgpt.com")
                || csp.contains("form-action 'self' http://127.0.0.1"),
            "CSP should permit validated redirect origin: {csp}"
        );

        // 2. POST /oauth/authorize Allow
        let form = format!(
            "csrf={}&client_id={}&redirect_uri={}&code_challenge={}&code_challenge_method=S256&requested_scope={}&scope={}&resource={}&state={}&decision=allow",
            pct(&self.csrf),
            pct(client_id),
            pct(redirect_uri),
            pct(&challenge),
            pct(requested_scope),
            pct(chosen_scope),
            pct(&resource),
            pct(&state),
        );
        let (status, headers, body) = self
            .send(self.owner_post_form("/oauth/authorize", form))
            .await;
        assert_eq!(
            status,
            StatusCode::SEE_OTHER,
            "POST authorize failed: {body}"
        );
        let loc = headers
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok())
            .expect("redirect location");
        assert!(loc.starts_with(redirect_uri), "{loc}");
        assert_eq!(
            extract_query_param(loc, "state").as_deref(),
            Some(state.as_str())
        );
        let code = extract_query_param(loc, "code").expect("authorization code");

        // 3. POST /oauth/token (public, no cookies or Tailscale header)
        let token_form = format!(
            "grant_type=authorization_code&code={}&redirect_uri={}&client_id={}&code_verifier={}&resource={}",
            pct(&code),
            pct(redirect_uri),
            pct(client_id),
            pct(&verifier),
            pct(&resource),
        );
        let (status, headers, body) = self
            .send(
                Request::post("/oauth/token")
                    .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                    .body(Body::from(token_form))
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::OK, "POST /oauth/token failed: {body}");
        assert_eq!(
            headers
                .get(header::CACHE_CONTROL)
                .and_then(|v| v.to_str().ok()),
            Some("no-store")
        );
        assert_eq!(
            headers.get(header::PRAGMA).and_then(|v| v.to_str().ok()),
            Some("no-cache")
        );
        let tok: Value = serde_json::from_str(&body).unwrap();
        let access = tok["access_token"].as_str().unwrap().to_owned();
        let refresh = tok["refresh_token"].as_str().unwrap().to_owned();
        assert!(access.starts_with("mxtp_at_"), "{access}");
        assert!(refresh.starts_with("mxtp_rt_"), "{refresh}");
        (access, refresh, tok)
    }

    async fn mcp_rpc(&self, access_token: &str, payload: Value) -> (StatusCode, HeaderMap, Value) {
        let (status, headers, body) = self
            .send(
                Request::post("/mcp")
                    .header(header::CONTENT_TYPE, "application/json")
                    .header(header::AUTHORIZATION, format!("Bearer {access_token}"))
                    .body(Body::from(payload.to_string()))
                    .unwrap(),
            )
            .await;
        let parsed = serde_json::from_str(&body).unwrap_or(Value::String(body));
        (status, headers, parsed)
    }
}

#[tokio::test]
async fn discovery_dcr_and_unauthenticated_mcp_work_without_cookies_or_tailscale() {
    for passkey_only in [false, true] {
        let hub = OAuthHub::new(passkey_only);

        // RFC 9728 protected resource discovery (both paths) without any auth headers.
        for path in [
            "/.well-known/oauth-protected-resource",
            "/.well-known/oauth-protected-resource/mcp",
        ] {
            let (status, _, body) = hub
                .send(Request::get(path).body(Body::empty()).unwrap())
                .await;
            assert_eq!(status, StatusCode::OK, "mode={passkey_only} {path}: {body}");
            let meta: Value = serde_json::from_str(&body).unwrap();
            assert_eq!(meta["resource"], format!("{ORIGIN}/mcp"));
            assert_eq!(meta["authorization_servers"], json!([ORIGIN]));
            assert_eq!(meta["bearer_methods_supported"], json!(["header"]));
            assert_eq!(
                meta["scopes_supported"],
                json!(["mixtape:read", "mixtape:write"])
            );
        }

        // RFC 8414 authorization server metadata.
        let (status, _, body) = hub
            .send(
                Request::get("/.well-known/oauth-authorization-server")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await;
        assert_eq!(status, StatusCode::OK, "{body}");
        let authz: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(authz["issuer"], ORIGIN);
        assert_eq!(
            authz["authorization_endpoint"],
            format!("{ORIGIN}/oauth/authorize")
        );
        assert_eq!(authz["token_endpoint"], format!("{ORIGIN}/oauth/token"));
        assert_eq!(
            authz["registration_endpoint"],
            format!("{ORIGIN}/oauth/register")
        );
        assert_eq!(authz["response_types_supported"], json!(["code"]));
        assert_eq!(
            authz["grant_types_supported"],
            json!(["authorization_code", "refresh_token"])
        );
        assert_eq!(authz["code_challenge_methods_supported"], json!(["S256"]));
        assert_eq!(
            authz["token_endpoint_auth_methods_supported"],
            json!(["none"])
        );

        // Unauthenticated /mcp returns 401 with RFC 9728 WWW-Authenticate header.
        for (method, accept) in [
            (Method::POST, None),
            (Method::GET, Some("text/event-stream")),
            (Method::DELETE, None),
        ] {
            let mut req = Request::builder().method(method).uri("/mcp");
            if let Some(a) = accept {
                req = req.header(header::ACCEPT, a);
            }
            let (status, headers, _) = hub.send(req.body(Body::empty()).unwrap()).await;
            assert_eq!(status, StatusCode::UNAUTHORIZED);
            let www = headers
                .get(header::WWW_AUTHENTICATE)
                .and_then(|v| v.to_str().ok())
                .expect("WWW-Authenticate header");
            assert_eq!(
                www,
                format!(
                    "Bearer resource_metadata=\"{ORIGIN}/.well-known/oauth-protected-resource\""
                )
            );
        }
    }
}

#[tokio::test]
async fn dcr_validates_redirect_uris_strictly_and_persists_0600() {
    let hub = OAuthHub::new(true);

    // Valid registration with HTTPS + loopback HTTP URIs.
    let (status, created) = hub
        .register(
            "ChatGPT Desktop",
            &[
                REDIRECT_URI,
                "http://127.0.0.1:8765/cb",
                "http://[::1]:8765/cb",
                "http://localhost:8765/cb",
            ],
        )
        .await;
    assert_eq!(status, StatusCode::CREATED, "{created}");
    assert!(
        created["client_id"]
            .as_str()
            .unwrap()
            .starts_with("mxtp_cli_")
    );
    assert_eq!(created["client_name"], "ChatGPT Desktop");

    let clients_file = hub.state_dir.join("oauth-clients.json");
    assert_eq!(
        fs::metadata(&clients_file).unwrap().permissions().mode() & 0o777,
        0o600
    );

    // Dangerous redirect URIs are rejected with 400 invalid_redirect_uri.
    for bad in [
        "javascript:alert(1)",
        "data:text/html,<b>hi</b>",
        "file:///etc/passwd",
        "http://evil.example/cb",
        "http://192.168.1.10/cb",
        "http://0177.0.0.1/cb",
        "https://chatgpt.com/cb#fragment",
        "https://user:pass@chatgpt.com/cb",
        "https://chatgpt.com/cb with spaces",
        // CSP-injection characters in host
        "https://a.example;sandbox/cb",
        "https://a.example,default-src/cb",
        "https://a.example'foo'/cb",
        // Scheme without explicit `//`
        "https:@example.com/cb",
        "https:example.com/cb",
        // Backslash in authority
        "https://a.example\\evil/cb",
    ] {
        let (status, err) = hub.register("Bad App", &[bad]).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{bad}: {err}");
        assert_eq!(err["error"], "invalid_redirect_uri", "{bad}: {err}");
    }

    // Empty redirect_uris rejected.
    let (status, err) = hub.register("Empty", &[]).await;
    assert_eq!(status, StatusCode::BAD_REQUEST);
    assert_eq!(err["error"], "invalid_redirect_uri");
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn authorize_requires_owner_session_never_open_redirects_and_burns_code_on_bad_verifier() {
    let hub = OAuthHub::new(true);
    let (status, reg) = hub.register("Claude Desktop", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED);
    let client_id = reg["client_id"].as_str().unwrap();
    let (verifier, challenge) = pkce_pair("authz-sec");

    let valid_path = format!(
        "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=S256&state=xyz",
        pct(client_id),
        pct(REDIRECT_URI),
        pct(&challenge),
    );

    // 1. Signed-out GET redirects to /signin?next=<encoded authorize URL>.
    let (status, headers, _) = hub
        .send(Request::get(&valid_path).body(Body::empty()).unwrap())
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let loc = headers
        .get(header::LOCATION)
        .and_then(|v| v.to_str().ok())
        .unwrap();
    assert!(loc.starts_with("/signin?next=/oauth/authorize%3F"), "{loc}");

    // Also verified in Tailscale mode: Tailscale login alone without passkey session redirects to /signin.
    let ts_hub = OAuthHub::new(false);
    let (status, headers, _) = ts_hub
        .send(
            Request::get(&valid_path)
                .header("tailscale-user-login", LOGIN)
                .body(Body::empty())
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let ts_loc = headers
        .get(header::LOCATION)
        .and_then(|v| v.to_str().ok())
        .unwrap();
    assert!(
        ts_loc.starts_with("/signin?next=/oauth/authorize%3F"),
        "{ts_loc}"
    );

    // 2. Unknown client_id or mismatched redirect_uri NEVER redirects (400 inline page).
    for bad_qs in [
        format!(
            "/oauth/authorize?client_id=mxtp_cli_unknown&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=S256",
            pct(REDIRECT_URI),
            pct(&challenge)
        ),
        format!(
            "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=S256",
            pct(client_id),
            pct("https://evil.example/steal"),
            pct(&challenge)
        ),
        // Mandatory PKCE S256: plain and missing must be refused.
        format!(
            "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=plain",
            pct(client_id),
            pct(REDIRECT_URI),
            pct(&challenge)
        ),
        format!(
            "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}",
            pct(client_id),
            pct(REDIRECT_URI),
            pct(&challenge)
        ),
    ] {
        let (status, headers, body) = hub.send(hub.owner_get(&bad_qs)).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{bad_qs}");
        assert!(
            headers.get(header::LOCATION).is_none(),
            "must never redirect on bad OAuth request: {bad_qs}"
        );
        assert!(body.contains("Connection refused"), "{body}");
    }

    // 3. Deny redirects with error=access_denied and state.
    let deny_form = format!(
        "csrf={}&client_id={}&redirect_uri={}&code_challenge={}&code_challenge_method=S256&requested_scope={}&scope=read&state=deny123&decision=deny",
        pct(&hub.csrf),
        pct(client_id),
        pct(REDIRECT_URI),
        pct(&challenge),
        pct("mixtape:read mixtape:write"),
    );
    let (status, headers, _) = hub
        .send(hub.owner_post_form("/oauth/authorize", deny_form))
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let deny_loc = headers
        .get(header::LOCATION)
        .and_then(|v| v.to_str().ok())
        .unwrap();
    assert!(deny_loc.starts_with(REDIRECT_URI), "{deny_loc}");
    assert_eq!(
        extract_query_param(deny_loc, "error").as_deref(),
        Some("access_denied")
    );
    assert_eq!(
        extract_query_param(deny_loc, "state").as_deref(),
        Some("deny123")
    );

    // 4. Allow mints code; wrong code_verifier fails AND burns the code atomically.
    let allow_form = format!(
        "csrf={}&client_id={}&redirect_uri={}&code_challenge={}&code_challenge_method=S256&requested_scope={}&scope=read_write&state=ok1&decision=allow",
        pct(&hub.csrf),
        pct(client_id),
        pct(REDIRECT_URI),
        pct(&challenge),
        pct("mixtape:read mixtape:write"),
    );
    let (status, headers, _) = hub
        .send(hub.owner_post_form("/oauth/authorize", allow_form))
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    let code = extract_query_param(
        headers
            .get(header::LOCATION)
            .and_then(|v| v.to_str().ok())
            .unwrap(),
        "code",
    )
    .unwrap();

    // First attempt: wrong verifier -> 400 invalid_grant.
    let bad_tok = format!(
        "grant_type=authorization_code&code={}&redirect_uri={}&client_id={}&code_verifier={}",
        pct(&code),
        pct(REDIRECT_URI),
        pct(client_id),
        pct("wrong-verifier-0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"),
    );
    let (status, _, body) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(bad_tok))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");

    // Second attempt: right verifier -> STILL 400 invalid_grant because code was burned!
    let right_tok = format!(
        "grant_type=authorization_code&code={}&redirect_uri={}&client_id={}&code_verifier={}",
        pct(&code),
        pct(REDIRECT_URI),
        pct(client_id),
        pct(&verifier),
    );
    let (status, _, body) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(right_tok))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn full_pkce_flow_scopes_rotation_replay_revoke_and_secret_hygiene() {
    let hub = OAuthHub::new(true);
    let (status, reg) = hub.register("ChatGPT Work", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED);
    let client_id = reg["client_id"].as_str().unwrap().to_owned();

    // --------------------------------------------------------- 1. Full Read & Write flow
    let (access_rw, refresh_rw, tok_rw) = hub
        .authorize_and_exchange(
            &client_id,
            REDIRECT_URI,
            "mixtape:read mixtape:write",
            "read_write",
            "rw-flow",
        )
        .await;
    assert_eq!(tok_rw["scope"], "mixtape:read mixtape:write");

    // initialize
    let (status, _, init) = hub
        .mcp_rpc(
            &access_rw,
            json!({
                "jsonrpc": "2.0",
                "id": 1,
                "method": "initialize",
                "params": { "protocolVersion": "2025-11-25" }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{init}");
    assert_eq!(init["result"]["serverInfo"]["name"], "mixtape");
    assert!(init["result"]["capabilities"]["tools"].is_object());
    assert!(init["result"]["capabilities"]["prompts"].is_object());
    assert!(init["result"]["capabilities"]["resources"].is_object());
    let init_instructions = init["result"]["instructions"].as_str().unwrap();
    assert!(
        init_instructions.contains("Keep responses concise."),
        "{init_instructions}"
    );
    assert!(init_instructions.contains("`pdf`"), "{init_instructions}");
    assert!(
        init_instructions.contains("`deploy-note`"),
        "{init_instructions}"
    );

    // notifications/initialized -> 202
    let (status, _, _) = hub
        .send(
            Request::post("/mcp")
                .header(header::CONTENT_TYPE, "application/json")
                .header(header::AUTHORIZATION, format!("Bearer {access_rw}"))
                .body(Body::from(
                    json!({"jsonrpc": "2.0", "method": "notifications/initialized"}).to_string(),
                ))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::ACCEPTED);

    // tools/list includes write tools
    let (status, _, list) = hub
        .mcp_rpc(
            &access_rw,
            json!({"jsonrpc": "2.0", "id": 2, "method": "tools/list"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    let rw_tool_names: Vec<&str> = list["result"]["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["name"].as_str().unwrap())
        .collect();
    assert!(
        rw_tool_names.contains(&"upsert_memory"),
        "{rw_tool_names:?}"
    );
    assert!(rw_tool_names.contains(&"read_skill"), "{rw_tool_names:?}");

    // prompts/list & prompts/get
    let (status, _, prompts) = hub
        .mcp_rpc(
            &access_rw,
            json!({"jsonrpc": "2.0", "id": 3, "method": "prompts/list"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    let prompt_names: Vec<&str> = prompts["result"]["prompts"]
        .as_array()
        .unwrap()
        .iter()
        .map(|p| p["name"].as_str().unwrap())
        .collect();
    assert!(prompt_names.contains(&"pdf"), "{prompt_names:?}");

    let (status, _, skill_prompt) = hub
        .mcp_rpc(
            &access_rw,
            json!({
                "jsonrpc": "2.0",
                "id": 4,
                "method": "prompts/get",
                "params": { "name": "pdf" }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        skill_prompt["result"]["messages"][0]["content"]["text"]
            .as_str()
            .unwrap()
            .contains("Use pdftotext.")
    );

    // resources/list & resources/read
    let (status, _, resources) = hub
        .mcp_rpc(
            &access_rw,
            json!({"jsonrpc": "2.0", "id": 5, "method": "resources/list"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    let uris: Vec<&str> = resources["result"]["resources"]
        .as_array()
        .unwrap()
        .iter()
        .map(|r| r["uri"].as_str().unwrap())
        .collect();
    assert!(uris.contains(&"mixtape://instructions/global"), "{uris:?}");
    assert!(uris.contains(&"mixtape://skills/pdf"), "{uris:?}");
    assert!(uris.contains(&"mixtape://memory/deploy-note"), "{uris:?}");

    let (status, _, res_read) = hub
        .mcp_rpc(
            &access_rw,
            json!({
                "jsonrpc": "2.0",
                "id": 6,
                "method": "resources/read",
                "params": { "uri": "mixtape://memory/deploy-note" }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        res_read["result"]["contents"][0]["text"]
            .as_str()
            .unwrap()
            .contains("Always run tests first.")
    );

    // Write tool works under Read & Write scope
    let before_commits = commits(&hub.knowledge);
    let secret_canary_body = "private-oauth-memory-body-canary-88123";
    let (status, _, write_resp) = hub
        .mcp_rpc(
            &access_rw,
            json!({
                "jsonrpc": "2.0",
                "id": 7,
                "method": "tools/call",
                "params": {
                    "name": "upsert_memory",
                    "arguments": {
                        "name": "oauth-note",
                        "content": format!("# OAuth note\n{secret_canary_body}\n")
                    }
                }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(write_resp["result"]["isError"], false, "{write_resp}");
    assert_eq!(commits(&hub.knowledge), before_commits + 1);

    // --------------------------------------------------------- 2. Read-only scope enforcement
    let (status, reg_ro) = hub.register("Claude Enterprise", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED);
    let client_ro = reg_ro["client_id"].as_str().unwrap().to_owned();
    let (ro_access, ro_refresh, ro_tok) = hub
        .authorize_and_exchange(
            &client_ro,
            REDIRECT_URI,
            "mixtape:read mixtape:write",
            "read",
            "ro-flow",
        )
        .await;
    assert_eq!(ro_tok["scope"], "mixtape:read");

    // Read-only initialize instructions tell the client write tools are disabled.
    let (status, _, ro_init) = hub
        .mcp_rpc(
            &ro_access,
            json!({
                "jsonrpc": "2.0",
                "id": 9,
                "method": "initialize",
                "params": { "protocolVersion": "2025-11-25" }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{ro_init}");
    let ro_instr = ro_init["result"]["instructions"].as_str().unwrap();
    assert!(ro_instr.contains("mixtape:read"), "{ro_instr}");
    assert!(ro_instr.contains("Write tools are disabled"), "{ro_instr}");

    let (status, _, ro_list) = hub
        .mcp_rpc(
            &ro_access,
            json!({"jsonrpc": "2.0", "id": 10, "method": "tools/list"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    let ro_names: Vec<&str> = ro_list["result"]["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["name"].as_str().unwrap())
        .collect();
    assert!(ro_names.contains(&"read_memory"));
    for forbidden_write in [
        "upsert_memory",
        "upsert_skill",
        "delete_skill",
        "set_skill_placement",
        "set_skill_agents",
        "bring_in",
        "add_skill_from_github",
        "request_secret_link",
    ] {
        assert!(
            !ro_names.contains(&forbidden_write),
            "read-only tools/list must hide {forbidden_write}"
        );
    }

    let before_ro = commits(&hub.knowledge);
    let (status, _, refused_write) = hub
        .mcp_rpc(
            &ro_access,
            json!({
                "jsonrpc": "2.0",
                "id": 11,
                "method": "tools/call",
                "params": {
                    "name": "upsert_memory",
                    "arguments": { "name": "blocked", "content": "# Nope\n" }
                }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(refused_write["result"]["isError"], true, "{refused_write}");
    assert_eq!(commits(&hub.knowledge), before_ro);

    // --------------------------------------------------------- 3. Refresh token rotation & replay detection
    let rotate_form = format!(
        "grant_type=refresh_token&refresh_token={}&client_id={}",
        pct(&ro_refresh),
        pct(&client_ro),
    );
    let (status, headers, body) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(rotate_form))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    assert_eq!(
        headers
            .get(header::CACHE_CONTROL)
            .and_then(|v| v.to_str().ok()),
        Some("no-store")
    );
    let rotated: Value = serde_json::from_str(&body).unwrap();
    let rotated_access = rotated["access_token"].as_str().unwrap().to_owned();
    let rotated_refresh = rotated["refresh_token"].as_str().unwrap().to_owned();
    assert_ne!(rotated_access, ro_access);
    assert_ne!(rotated_refresh, ro_refresh);

    // Old access token stops working; new access token works.
    let (status, _, _) = hub
        .mcp_rpc(
            &ro_access,
            json!({"jsonrpc": "2.0", "id": 12, "method": "ping"}),
        )
        .await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    let (status, _, ping2) = hub
        .mcp_rpc(
            &rotated_access,
            json!({"jsonrpc": "2.0", "id": 13, "method": "ping"}),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{ping2}");

    // Replay the old (rotated) refresh token -> fails AND revokes the entire grant family!
    let replay_form = format!(
        "grant_type=refresh_token&refresh_token={}&client_id={}",
        pct(&ro_refresh),
        pct(&client_ro),
    );
    let (status, _, _) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(replay_form))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // The newly rotated access AND refresh tokens are now dead too!
    let (status, _, _) = hub
        .mcp_rpc(
            &rotated_access,
            json!({"jsonrpc": "2.0", "id": 14, "method": "ping"}),
        )
        .await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    let dead_refresh = format!(
        "grant_type=refresh_token&refresh_token={}&client_id={}",
        pct(&rotated_refresh),
        pct(&client_ro),
    );
    let (status, _, _) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(dead_refresh))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // --------------------------------------------------------- 4. Settings → Connected apps 1-click revoke
    let (status, _, settings_html) = hub.send(hub.owner_get("/settings")).await;
    assert_eq!(status, StatusCode::OK);
    assert!(
        settings_html.contains("id=\"connected-apps\""),
        "{settings_html}"
    );
    assert!(
        settings_html.contains(&format!("{ORIGIN}/mcp")),
        "{settings_html}"
    );
    assert!(settings_html.contains("ChatGPT Work"), "{settings_html}");
    assert!(
        settings_html.contains("Read &amp; write") || settings_html.contains("Read &#38; write"),
        "{settings_html}"
    );
    // Extract revoke action path `/settings/connected-apps/<id>/revoke`
    let marker = "action=\"/settings/connected-apps/";
    let start = settings_html.find(marker).expect("revoke form") + "action=\"".len();
    let end = start + settings_html[start..].find('"').unwrap();
    let revoke_path = settings_html[start..end].to_owned();

    // Missing CSRF is rejected.
    let (status, _, _) = hub
        .send(hub.owner_post_form(&revoke_path, "csrf=wrong".to_owned()))
        .await;
    assert_eq!(status, StatusCode::FORBIDDEN);

    // Valid CSRF revokes immediately.
    let (status, headers, _) = hub
        .send(hub.owner_post_form(&revoke_path, format!("csrf={}", pct(&hub.csrf))))
        .await;
    assert_eq!(status, StatusCode::SEE_OTHER);
    assert_eq!(
        headers.get(header::LOCATION).and_then(|v| v.to_str().ok()),
        Some("/settings?flash=app_revoked#connected-apps")
    );

    // Revoked access token and refresh token fail immediately.
    let (status, _, _) = hub
        .mcp_rpc(
            &access_rw,
            json!({"jsonrpc": "2.0", "id": 15, "method": "ping"}),
        )
        .await;
    assert_eq!(status, StatusCode::UNAUTHORIZED);
    let revoked_refresh = format!(
        "grant_type=refresh_token&refresh_token={}&client_id={}",
        pct(&refresh_rw),
        pct(&client_id),
    );
    let (status, _, _) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(revoked_refresh))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::BAD_REQUEST);

    // --------------------------------------------------------- 5. Secret hygiene & audit log
    let tokens_path = hub.state_dir.join("oauth-tokens.json");
    assert_eq!(
        fs::metadata(&tokens_path).unwrap().permissions().mode() & 0o777,
        0o600
    );
    let tokens_disk = fs::read_to_string(&tokens_path).unwrap();
    for secret in [
        &access_rw,
        &refresh_rw,
        &ro_access,
        &ro_refresh,
        &rotated_access,
        &rotated_refresh,
    ] {
        assert!(
            !tokens_disk.contains(secret),
            "plaintext token leaked into oauth-tokens.json!"
        );
    }

    // Wait briefly for the async gateway UseLog writer to flush, then verify audit entries.
    let log_path = hub.state_dir.join("gateway-log.jsonl");
    let mut log_text = String::new();
    for _ in 0..40 {
        log_text = fs::read_to_string(&log_path).unwrap_or_default();
        if log_text.contains("\"reason\":\"read-only scope\"")
            && log_text.contains("\"machine\":\"oauth:ChatGPT Work\"")
        {
            break;
        }
        tokio::time::sleep(std::time::Duration::from_millis(25)).await;
    }
    assert!(
        log_text.contains("\"machine\":\"oauth:ChatGPT Work\""),
        "{log_text}"
    );
    assert!(
        log_text.contains("\"machine\":\"oauth:Claude Enterprise\""),
        "{log_text}"
    );
    assert!(
        log_text.contains("\"reason\":\"read-only scope\""),
        "{log_text}"
    );
    assert!(
        !log_text.contains(secret_canary_body),
        "tool arguments/content must never appear in gateway-log.jsonl"
    );
    for secret in [&access_rw, &refresh_rw, &ro_access, &rotated_access] {
        assert!(
            !log_text.contains(secret),
            "OAuth token must never appear in gateway-log.jsonl"
        );
    }
}

#[tokio::test]
async fn unauthenticated_get_mcp_never_leaks_hub_html() {
    for passkey_only in [false, true] {
        let hub = OAuthHub::new(passkey_only);

        // Unauthenticated browser GET /mcp with Accept: text/html must NOT return Hub HTML.
        let (status, headers, body) = hub
            .send(
                Request::get("/mcp")
                    .header(header::ACCEPT, "text/html,application/xhtml+xml")
                    .body(Body::empty())
                    .unwrap(),
            )
            .await;
        if passkey_only {
            assert_eq!(status, StatusCode::SEE_OTHER, "{body}");
            let loc = headers
                .get(header::LOCATION)
                .and_then(|v| v.to_str().ok())
                .unwrap_or_default();
            assert!(loc.starts_with("/signin?next=/mcp"), "{loc}");
        } else {
            assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
        }
        let lower = body.to_ascii_lowercase();
        assert!(!lower.contains("<html"), "leaked Hub HTML: {body}");
        assert!(!lower.contains("<!doctype"), "leaked Hub HTML: {body}");

        // GET /mcp with a fake Bearer token (with or without Accept: text/html) returns 401
        // with RFC 9728 WWW-Authenticate and zero Hub HTML.
        for accept in [Some("text/html"), None] {
            let mut req = Request::get("/mcp").header(header::AUTHORIZATION, "Bearer fake");
            if let Some(a) = accept {
                req = req.header(header::ACCEPT, a);
            }
            let (status, headers, body) = hub.send(req.body(Body::empty()).unwrap()).await;
            assert_eq!(status, StatusCode::UNAUTHORIZED, "{body}");
            assert!(
                headers.get(header::WWW_AUTHENTICATE).is_some(),
                "expected WWW-Authenticate on 401"
            );
            let lower = body.to_ascii_lowercase();
            assert!(!lower.contains("<html"), "leaked Hub HTML: {body}");
            assert!(!lower.contains("<!doctype"), "leaked Hub HTML: {body}");
        }
    }
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn dcr_rejects_oversized_body_and_protects_active_grant_clients_when_full() {
    let mut hub = OAuthHub::new(true);

    // 1. >16 KiB body is rejected with 413 Payload Too Large.
    let huge_name = "A".repeat(17 * 1024);
    let huge_body = json!({
        "client_name": huge_name,
        "redirect_uris": [REDIRECT_URI],
    })
    .to_string();
    let (status, _, _) = hub
        .send(
            Request::post("/oauth/register")
                .header(header::CONTENT_TYPE, "application/json")
                .body(Body::from(huge_body))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::PAYLOAD_TOO_LARGE);

    // 2. Register an active-grant client, then fill the store to MAX_CLIENTS (64) with
    //    63 unused newer clients so naive oldest-first eviction would target the active one.
    let (status, active_reg) = hub.register("Active App", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED);
    let active_cid = active_reg["client_id"].as_str().unwrap().to_owned();
    let (_access, active_refresh, _) = hub
        .authorize_and_exchange(
            &active_cid,
            REDIRECT_URI,
            "mixtape:read",
            "read",
            "active-protect",
        )
        .await;

    let clients_path = hub.state_dir.join("oauth-clients.json");
    let tokens_path = hub.state_dir.join("oauth-tokens.json");
    let mut clients: Vec<Value> =
        serde_json::from_str(&fs::read_to_string(&clients_path).unwrap()).unwrap();
    // Make the active client the oldest entry in the file.
    clients[0]["created"] = json!(1);
    clients[0]["last_used"] = json!(1);
    for i in 1..64 {
        clients.push(json!({
            "client_id": format!("mxtp_cli_{i:024x}"),
            "client_name": format!("Unused {i}"),
            "redirect_uris": [REDIRECT_URI],
            "created": 100 + i,
        }));
    }
    fs::write(&clients_path, serde_json::to_vec_pretty(&clients).unwrap()).unwrap();
    hub.reopen();

    // Registering a new client succeeds by evicting an unused client, never the active one.
    let (status, new_reg) = hub.register("Newcomer", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED, "{new_reg}");
    let after_clients: Vec<Value> =
        serde_json::from_str(&fs::read_to_string(&clients_path).unwrap()).unwrap();
    assert!(
        after_clients
            .iter()
            .any(|c| c["client_id"].as_str() == Some(active_cid.as_str())),
        "active-grant client must never be evicted"
    );
    // Its refresh token still rotates cleanly.
    let (status, _, body) = hub
        .send(
            Request::post("/oauth/token")
                .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
                .body(Body::from(format!(
                    "grant_type=refresh_token&refresh_token={}&client_id={}",
                    pct(&active_refresh),
                    pct(&active_cid),
                )))
                .unwrap(),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{body}");

    // 3. When ALL 64 clients hold active non-expired grants, /oauth/register returns
    //    503 temporarily_unavailable and evicts nobody.
    let now = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap()
        .as_secs();
    let mut grants: Vec<Value> =
        serde_json::from_str(&fs::read_to_string(&tokens_path).unwrap()).unwrap();
    for (i, c) in after_clients.iter().enumerate() {
        let cid = c["client_id"].as_str().unwrap();
        if grants.iter().any(|g| g["client_id"].as_str() == Some(cid)) {
            continue;
        }
        grants.push(json!({
            "id": format!("{i:016x}"),
            "client_id": cid,
            "client_name": c["client_name"].as_str().unwrap_or("App"),
            "scope": "read_only",
            "created": now,
            "access_token_hash": format!("{i:064x}"),
            "access_expires_at": now + 3600,
            "refresh_token_hash": format!("{:064x}", i + 10_000),
            "refresh_expires_at": now + 86_400,
            "previous_refresh_hashes": [],
        }));
    }
    fs::write(&tokens_path, serde_json::to_vec_pretty(&grants).unwrap()).unwrap();
    hub.reopen();

    let (status, err) = hub.register("Blocked App", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::SERVICE_UNAVAILABLE, "{err}");
    assert_eq!(err["error"], "temporarily_unavailable", "{err}");
    let still_clients: Vec<Value> =
        serde_json::from_str(&fs::read_to_string(&clients_path).unwrap()).unwrap();
    assert_eq!(still_clients.len(), 64);
    assert!(
        still_clients
            .iter()
            .any(|c| c["client_id"].as_str() == Some(active_cid.as_str()))
    );
}

#[tokio::test]
async fn xss_client_name_is_html_escaped_in_authorize_and_settings() {
    let hub = OAuthHub::new(true);
    let xss = "<script>alert(1)</script>";
    let (status, reg) = hub.register(xss, &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED, "{reg}");
    let client_id = reg["client_id"].as_str().unwrap().to_owned();

    let (_verifier, challenge) = pkce_pair("xss-check");
    let auth_url = format!(
        "/oauth/authorize?client_id={}&redirect_uri={}&response_type=code&code_challenge={}&code_challenge_method=S256&scope={}&state=st-xss",
        pct(&client_id),
        pct(REDIRECT_URI),
        pct(&challenge),
        pct("mixtape:read"),
    );
    let (status, _, auth_html) = hub.send(hub.owner_get(&auth_url)).await;
    assert_eq!(status, StatusCode::OK, "{auth_html}");
    assert!(
        !auth_html.contains(xss),
        "raw script tag must never appear in /oauth/authorize: {auth_html}"
    );
    assert!(
        auth_html.contains("&#60;script&#62;alert(1)&#60;/script&#62;")
            || auth_html.contains("&lt;script&gt;alert(1)&lt;/script&gt;"),
        "escaped client name should appear in /oauth/authorize: {auth_html}"
    );

    // Authorize and exchange so the client appears in Settings → Connected apps.
    let _ = hub
        .authorize_and_exchange(&client_id, REDIRECT_URI, "mixtape:read", "read", "xss-done")
        .await;
    let (status, _, settings_html) = hub.send(hub.owner_get("/settings")).await;
    assert_eq!(status, StatusCode::OK, "{settings_html}");
    assert!(
        !settings_html.contains(xss),
        "raw script tag must never appear in /settings: {settings_html}"
    );
    assert!(
        settings_html.contains("&#60;script&#62;alert(1)&#60;/script&#62;")
            || settings_html.contains("&lt;script&gt;alert(1)&lt;/script&gt;"),
        "escaped client name should appear in /settings: {settings_html}"
    );
}

#[tokio::test]
async fn propose_hook_refused_for_read_only_oauth_and_retained_for_write_oauth() {
    let hub = OAuthHub::new(true);
    let (status, reg) = hub.register("ChatGPT Desktop", &[REDIRECT_URI]).await;
    assert_eq!(status, StatusCode::CREATED, "{reg}");
    let client_id = reg["client_id"].as_str().unwrap().to_owned();

    // 1. Read-only OAuth grant (`mixtape:read`) hides and refuses `propose_hook`.
    let (read_token, _, _) = hub
        .authorize_and_exchange(&client_id, REDIRECT_URI, "mixtape:read", "read", "ro-hook")
        .await;
    let (status, _, list_json) = hub
        .mcp_rpc(
            &read_token,
            json!({ "jsonrpc": "2.0", "id": 1, "method": "tools/list" }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{list_json}");
    let read_names: Vec<&str> = list_json["result"]["tools"]
        .as_array()
        .unwrap()
        .iter()
        .map(|t| t["name"].as_str().unwrap())
        .collect();
    assert!(!read_names.contains(&"propose_hook"), "{read_names:?}");

    let (status, _, call_json) = hub
        .mcp_rpc(
            &read_token,
            json!({
                "jsonrpc": "2.0",
                "id": 2,
                "method": "tools/call",
                "params": {
                    "name": "propose_hook",
                    "arguments": {
                        "name": "ro-attempt",
                        "event": "stop",
                        "script": "#!/bin/sh\nexit 0\n"
                    }
                }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{call_json}");
    assert_eq!(call_json["result"]["isError"], true, "{call_json}");
    assert!(
        call_json["result"]["content"][0]["text"]
            .as_str()
            .unwrap()
            .contains("mixtape:read"),
        "{call_json}"
    );

    // 2. Read-write OAuth grant (`mixtape:read mixtape:write`) stages hook proposals and
    //    they survive `forget_unpaired` (zero paired clients!) and render on `/hooks`.
    let (write_token, _, _) = hub
        .authorize_and_exchange(
            &client_id,
            REDIRECT_URI,
            "mixtape:read mixtape:write",
            "read_write",
            "rw-hook",
        )
        .await;
    let (status, _, staged_json) = hub
        .mcp_rpc(
            &write_token,
            json!({
                "jsonrpc": "2.0",
                "id": 3,
                "method": "tools/call",
                "params": {
                    "name": "propose_hook",
                    "arguments": {
                        "name": "oauth-staged",
                        "event": "stop",
                        "description": "Proposed from remote app",
                        "script": "#!/bin/sh\nexit 0\n"
                    }
                }
            }),
        )
        .await;
    assert_eq!(status, StatusCode::OK, "{staged_json}");
    assert_eq!(staged_json["result"]["isError"], false, "{staged_json}");

    // Loading /hooks triggers `forget_unpaired(&clients)` with 0 paired clients:
    // the OAuth proposal MUST stay visible with "Agent via ChatGPT Desktop" provenance!
    let (status, _, hooks_html) = hub.send(hub.owner_get("/hooks")).await;
    assert_eq!(status, StatusCode::OK, "{hooks_html}");
    assert!(hooks_html.contains("oauth-staged"), "{hooks_html}");
    assert!(
        hooks_html.contains("Agent via ChatGPT Desktop"),
        "{hooks_html}"
    );
}
