//! End-to-end integration tests for `mxtp t3-overlay` (`mixtape_client::t3_overlay`).

use std::os::unix::fs::PermissionsExt as _;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use axum::extract::State as AxumState;
use axum::http::{HeaderMap, StatusCode, header};
use axum::response::IntoResponse;
use axum::routing::{get, post};
use axum::{Json, Router};
use mixtape_client::config::Paths;
use mixtape_client::last::LastUpdate;
use mixtape_client::t3_overlay::api::{T3_DESKTOP_DEV_ORIGIN, T3_DESKTOP_ORIGIN};
use mixtape_client::t3_overlay::crypto::{
    self, OverlayIdentity, handshake_proof_payload, response_proof_payload, sha256_hex,
    verify_proof,
};
use mixtape_client::t3_overlay::proxy::{
    DESKTOP_FRONTEND_HEADER, DESKTOP_FRONTEND_KEY, DESKTOP_FRONTEND_PROOF,
    DESKTOP_FRONTEND_WATCH_PATH, OVERLAY_CORE_SCRIPT_PATH, OVERLAY_FONT_PATH, OVERLAY_SCRIPT_PATH,
};
use mixtape_client::t3_overlay::{
    DesktopOpenConfig, OverlaySession, OverlayState, UpstreamOrigin, app, serve_with_session,
    session_path,
};
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt as _, AsyncWriteExt as _};
use zeroize::Zeroizing;

async fn spawn_router(router: Router) -> (u16, tokio::task::JoinHandle<()>) {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let handle = tokio::spawn(async move {
        let _ = axum::serve(listener, router).await;
    });
    (port, handle)
}

fn no_redirect_client() -> reqwest::Client {
    reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap()
}

fn hdr(resp: &reqwest::Response, name: impl reqwest::header::AsHeaderName) -> &str {
    resp.headers().get(name).unwrap().to_str().unwrap()
}

fn has_hdr(resp: &reqwest::Response, name: impl reqwest::header::AsHeaderName) -> bool {
    resp.headers().get(name).is_some()
}

async fn spawn_mock_gateway() -> (u16, Arc<MockGatewayCalls>, tokio::task::JoinHandle<()>) {
    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, handle) = spawn_router(gw_router).await;
    (gw_port, gw_log, handle)
}

struct OverlayHarness {
    _tmp: Option<tempfile::TempDir>,
    paths: Paths,
    state: Arc<OverlayState>,
    port: u16,
    token: String,
    gw_log: Option<Arc<MockGatewayCalls>>,
    client: reqwest::Client,
    _handles: Vec<tokio::task::JoinHandle<()>>,
}

impl OverlayHarness {
    async fn spawn_inner(
        tmp: Option<tempfile::TempDir>,
        paths: Paths,
        upstream: impl FnOnce(u16) -> UpstreamOrigin,
        configure: impl FnOnce(&mut OverlayState),
        gw_log: Option<Arc<MockGatewayCalls>>,
        mut handles: Vec<tokio::task::JoinHandle<()>>,
    ) -> Self {
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
        let token = identity.api_token().to_owned();
        let mut state =
            OverlayState::with_parts(paths.clone(), identity, upstream(port), port).unwrap();
        state.disable_local_sync = true;
        configure(&mut state);
        let state = Arc::new(state);
        let router = app(Arc::clone(&state));
        handles.push(tokio::spawn(async move {
            let _ = axum::serve(listener, router).await;
        }));
        Self {
            _tmp: tmp,
            paths,
            state,
            port,
            token,
            gw_log,
            client: no_redirect_client(),
            _handles: handles,
        }
    }

    async fn spawn_on_paths(
        paths: Paths,
        upstream: impl FnOnce(u16) -> UpstreamOrigin,
        configure: impl FnOnce(&mut OverlayState),
    ) -> Self {
        Self::spawn_inner(None, paths, upstream, configure, None, Vec::new()).await
    }

    async fn spawn(
        setup: impl FnOnce(&std::path::Path, &Paths),
        upstream: impl FnOnce(&std::path::Path, u16) -> UpstreamOrigin,
        configure: impl FnOnce(&mut OverlayState),
    ) -> Self {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().to_path_buf();
        let paths = Paths::new(&root);
        setup(&root, &paths);
        Self::spawn_inner(
            Some(tmp),
            paths,
            |p| upstream(&root, p),
            configure,
            None,
            Vec::new(),
        )
        .await
    }

    async fn spawn_with_gateway(
        setup: impl FnOnce(&std::path::Path, &Paths),
        upstream: impl FnOnce(&std::path::Path, u16) -> UpstreamOrigin,
        configure: impl FnOnce(&mut OverlayState),
    ) -> Self {
        let (gw_port, gw_log, gw_handle) = spawn_mock_gateway().await;
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().to_path_buf();
        let paths = Paths::new(&root);
        setup(&root, &paths);
        Self::spawn_inner(
            Some(tmp),
            paths,
            |p| upstream(&root, p),
            |s| {
                s.gateway_override = Some((
                    format!("http://127.0.0.1:{gw_port}"),
                    Zeroizing::new("atg_test_gateway_token".to_owned()),
                ));
                configure(s);
            },
            Some(gw_log),
            vec![gw_handle],
        )
        .await
    }

    async fn spawn_api() -> Self {
        Self::spawn_with_gateway(
            |_, _| {},
            |_, p| UpstreamOrigin::fixed("http://127.0.0.1:1", p),
            |s| s.startup_retry_budget = Duration::ZERO,
        )
        .await
    }

    fn url(&self, path: &str) -> String {
        format!("http://127.0.0.1:{}{path}", self.port)
    }

    fn api_url(&self, path: &str) -> String {
        format!("http://127.0.0.1:{}/__mixtape__/api{path}", self.port)
    }

    fn authed(&self, method: reqwest::Method, path: &str) -> reqwest::RequestBuilder {
        self.client
            .request(method, self.api_url(path))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {}", self.token))
    }

    async fn get_json(&self, path: &str) -> Value {
        self.authed(reqwest::Method::GET, path)
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap()
    }

    async fn post_json(&self, path: &str, body: &Value) -> reqwest::Response {
        self.authed(reqwest::Method::POST, path)
            .json(body)
            .send()
            .await
            .unwrap()
    }

    async fn post_json_value(&self, path: &str, body: &Value) -> Value {
        self.post_json(path, body).await.json().await.unwrap()
    }

    async fn put_json(&self, path: &str, body: &Value) -> reqwest::Response {
        self.authed(reqwest::Method::PUT, path)
            .json(body)
            .send()
            .await
            .unwrap()
    }

    async fn delete_api(&self, path: &str) -> reqwest::Response {
        self.authed(reqwest::Method::DELETE, path)
            .send()
            .await
            .unwrap()
    }
}

#[derive(Default)]
struct MockGatewayCalls {
    calls: Mutex<Vec<(String, Value)>>,
}

#[allow(clippy::too_many_lines)]
async fn mock_gateway_handler(
    AxumState(log): AxumState<Arc<MockGatewayCalls>>,
    headers: HeaderMap,
    Json(body): Json<Value>,
) -> impl IntoResponse {
    let auth = headers
        .get(header::AUTHORIZATION)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    if auth != "Bearer atg_test_gateway_token" {
        return (StatusCode::UNAUTHORIZED, "bad gateway token").into_response();
    }
    let id = body.get("id").cloned().unwrap_or(json!(1));
    let tool = body
        .pointer("/params/name")
        .and_then(Value::as_str)
        .unwrap_or("")
        .to_owned();
    let args = body
        .pointer("/params/arguments")
        .cloned()
        .unwrap_or_else(|| json!({}));
    log.calls.lock().unwrap().push((tool.clone(), args.clone()));

    let (is_error, payload) = match tool.as_str() {
        "mixtape_status" => (
            false,
            json!({
                "hub_name": "test-hub",
                "hub_url": "https://hub.example.test",
                "latest_update": 12,
                "counts": {
                    "skills": { "total": 2, "private": 2, "public": 0, "project": 0 },
                    "instructions": 1,
                    "memory": 1,
                    "hooks": 1,
                    "mcp_servers": { "local": 0, "gateway": 1, "builtin": 1, "total": 2 },
                    "pending_review_items": { "total": 0 }
                }
            }),
        ),
        "list_skills" => (
            false,
            json!({
                "count": 1,
                "skills": [{ "name": "deploy", "scope": "private", "description": "Deploy flow" }]
            }),
        ),
        "read_skill" => (
            false,
            json!({
                "name": args["name"],
                "scope": args["scope"],
                "content": "# Deploy\nSteps."
            }),
        ),
        "upsert_skill" => {
            if args["content"]
                .as_str()
                .is_some_and(|c| c.contains("sk-secret-token"))
            {
                (true, json!("Refused: looks like a secret key."))
            } else {
                (
                    false,
                    json!({ "ok": true, "name": args["name"], "scope": args["scope"] }),
                )
            }
        }
        "delete_skill" => (false, json!({ "deleted": true, "name": args["name"] })),
        "add_skill_from_github" => (
            false,
            json!({
                "ok": true,
                "repo": args["repo"],
                "target": args.get("target").cloned().unwrap_or(json!("private")),
                "files": ["imported-skill"]
            }),
        ),
        "set_skill_agents" => (
            false,
            json!({
                "ok": true,
                "name": args["name"],
                "scope": args["scope"],
                "on": args["on"],
                "agent": args.get("agent").cloned().unwrap_or(Value::Null),
            }),
        ),
        "set_skill_placement" => (
            false,
            json!({
                "ok": true,
                "name": args["name"],
                "scope": args["scope"],
                "agents_off": args.get("agents_off").cloned().unwrap_or(Value::Null),
                "only_projects": args.get("only_projects").cloned().unwrap_or(Value::Null),
            }),
        ),
        "list_review_items" => (
            false,
            json!({
                "hub": "test-hub",
                "count": 2,
                "can_bring_in": 1,
                "items": [
                    {
                        "id": "skill:handcrafted",
                        "kind": "skill-outside",
                        "title": "Skill handcrafted is outside Mixtape on test-hub, at ~/.claude/skills/handcrafted",
                        "fix": "bring_in",
                        "how": "bring_in copies it into Global; mxtp links it into every agent on every machine."
                    },
                    {
                        "id": null,
                        "kind": "mcp-duplicate",
                        "title": "search is in Mixtape and also set up by hand in Claude Code on test-hub",
                        "fix": "on_machine",
                        "how": "Run `claude mcp remove search -s user`.",
                        "machine": "test-hub"
                    }
                ],
                "next_step": "Call bring_in with the ids you want."
            }),
        ),
        "bring_in" => (
            false,
            json!({
                "brought_in": args.get("ids").cloned().unwrap_or_else(|| json!(["skill:handcrafted"])),
                "left": [],
                "commits": ["abc1234"]
            }),
        ),
        "request_secret_link" => (
            false,
            json!({
                "link_id": "tok_123",
                "connect_url": "https://hub.example.test/mcp/connect/tok_123",
                "expires_at": 1_900_000_000u64,
                "instructions": "Open connect_url in the hub."
            }),
        ),
        "list_artifacts" => (
            false,
            json!({
                "count": 1,
                "artifacts": [{
                    "slug": "q3-report",
                    "title": "Q3 Report",
                    "visibility": "private",
                    "live": 1,
                    "preview": 2,
                    "latest": 2,
                    "updated_at": 1_700_000_000u64,
                    "shares": 0,
                    "deleted": false
                }]
            }),
        ),
        "read_artifact" => (
            false,
            json!({
                "artifact": {
                    "slug": args["slug"],
                    "title": "Q3 Report",
                    "visibility": "private",
                    "live": 1,
                    "preview": 2,
                    "latest": 2
                },
                "shares": 0,
                "version": 1,
                "versions": [
                    { "version": 2, "message": "Draft charts", "files": 2, "total_bytes": 4096 },
                    { "version": 1, "message": "Initial", "files": 1, "total_bytes": 1024 }
                ],
                "files": [
                    { "path": "index.html", "size": 1024, "mime": "text/html" }
                ]
            }),
        ),
        "list_artifact_comments" => (
            false,
            json!({
                "count": 1,
                "comments": [
                    { "id": "c1", "version": 2, "path": "index.html", "body": "Tighten chart legend", "resolved": false }
                ]
            }),
        ),
        "promote_artifact" => (
            false,
            json!({
                "artifact": {
                    "slug": args["slug"],
                    "title": "Q3 Report",
                    "visibility": "private",
                    "live": args["version"],
                    "preview": args["version"],
                    "latest": args["version"]
                }
            }),
        ),
        "list_subagents" => (
            false,
            json!({
                "count": 1,
                "subagents": [{
                    "name": "code-reviewer",
                    "file": "agents/code-reviewer.md",
                    "description": "Reviews diffs carefully",
                    "fields": [{ "key": "model", "value": "sonnet" }],
                    "problem": null
                }]
            }),
        ),
        "read_subagent" => (
            false,
            json!({
                "name": args["name"],
                "file": "agents/code-reviewer.md",
                "description": "Reviews diffs carefully",
                "fields": [],
                "content": "---\nname: code-reviewer\ndescription: Reviews diffs carefully\n---\n\nReview carefully.\n"
            }),
        ),
        "upsert_subagent" | "delete_subagent" | "upsert_memory" => {
            (false, json!({ "ok": true, "name": args["name"] }))
        }
        "list_memory" => (
            false,
            json!({
                "count": 1,
                "memory": [{ "name": "notes", "file": "memory/notes.md", "kind": "project", "host": "all" }]
            }),
        ),
        "read_memory" => (
            false,
            json!({ "name": "notes", "file": "memory/notes.md", "content": "# Notes\nHello" }),
        ),
        "list_instructions" => (
            false,
            json!({
                "count": 1,
                "instructions": [{ "scope": "global", "file": "AGENTS.md", "bytes": 18 }]
            }),
        ),
        "read_instruction" => (
            false,
            json!({ "scope": "global", "file": "AGENTS.md", "content": "# Global Rules\n" }),
        ),
        "upsert_instruction" => (false, json!({ "ok": true })),
        "list_hooks" => (
            false,
            json!({ "count": 1, "hooks": [{ "name": "guard", "scope": "global", "event": "PreToolUse" }] }),
        ),
        "list_mcp_servers" => (
            false,
            json!({
                "builtin": { "name": "mixtape", "kind": "builtin" },
                "local": [],
                "gateway": [{ "name": "search", "kind": "remote", "key_names": ["search_api_key"] }],
                "keystore_key_names": ["search_api_key"]
            }),
        ),
        _ => (true, json!(format!("Unknown tool {tool}"))),
    };

    let text = if is_error {
        payload.as_str().unwrap_or("error").to_owned()
    } else {
        serde_json::to_string(&payload).unwrap()
    };
    Json(json!({
        "jsonrpc": "2.0",
        "id": id,
        "result": {
            "content": [{ "type": "text", "text": text }],
            "isError": is_error
        }
    }))
    .into_response()
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn signed_proxy_injects_overlay_streams_heartbeat_and_verifies_ml_dsa_44() {
    // 1. Mock stock T3 UI upstream server.
    let upstream_router = Router::new()
        .route(
            "/",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                    "<!doctype html><html><body><div id=\"root\">T3</div></body></html>",
                )
            }),
        )
        .route(
            "/assets/app.js",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "application/javascript")],
                    "console.log('stock-t3');",
                )
            }),
        );
    let (upstream_port, _up_handle) = spawn_router(upstream_router).await;

    let h = OverlayHarness::spawn(
        |root, _| {
            let runtime_file = root.join(".t3/userdata/server-runtime.json");
            std::fs::create_dir_all(runtime_file.parent().unwrap()).unwrap();
            std::fs::write(
                &runtime_file,
                format!(r#"{{"origin":"http://127.0.0.1:{upstream_port}"}}"#),
            )
            .unwrap();
        },
        |root, port| {
            UpstreamOrigin::from_runtime_path(root.join(".t3/userdata/server-runtime.json"), port)
        },
        |s| {
            s.heartbeat = Duration::from_millis(60);
            s.startup_retry_budget = Duration::ZERO;
        },
    )
    .await;
    let runtime_file = h.paths.home.join(".t3/userdata/server-runtime.json");
    let overlay_port = h.port;
    let expected_pk = h.state.identity.public_key_b64url().to_owned();
    let expected_fp = h.state.identity.fingerprint().to_owned();
    let expected_instance = h.state.identity.instance().to_owned();

    // 3. Keypair persistence & 0600 permissions check.
    let mode = std::fs::metadata(&h.paths.t3_overlay_key)
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(mode, 0o600);
    let reloaded = OverlayIdentity::load_or_create(&h.paths.t3_overlay_key).unwrap();
    assert_eq!(reloaded.public_key_b64url(), expected_pk);
    assert_eq!(reloaded.fingerprint(), expected_fp);

    // 4. Handshake & SSE heartbeat on GET /@t3code/desktop-frontend.
    let challenge = "0123456789abcdef0123456789abcdef";
    let mut stream = tokio::net::TcpStream::connect(("127.0.0.1", overlay_port))
        .await
        .unwrap();
    let req_raw = format!(
        "GET {DESKTOP_FRONTEND_WATCH_PATH} HTTP/1.1\r\nHost: 127.0.0.1:{overlay_port}\r\n{DESKTOP_FRONTEND_HEADER}: {challenge}\r\n\r\n"
    );
    stream.write_all(req_raw.as_bytes()).await.unwrap();
    let mut buf = Vec::new();
    let mut chunk = [0u8; 4096];
    let deadline = tokio::time::Instant::now() + Duration::from_secs(2);
    while tokio::time::Instant::now() < deadline {
        if let Ok(Ok(n)) =
            tokio::time::timeout(Duration::from_millis(300), stream.read(&mut chunk)).await
            && n > 0
        {
            buf.extend_from_slice(&chunk[..n]);
            let text = String::from_utf8_lossy(&buf);
            if text.contains(": connected\n\n") && text.contains(": ping\n\n") {
                break;
            }
        }
    }
    let watch_resp = String::from_utf8_lossy(&buf);
    assert!(watch_resp.starts_with("HTTP/1.1 200"), "{watch_resp}");
    assert!(
        watch_resp
            .to_ascii_lowercase()
            .contains("content-type: text/event-stream"),
        "{watch_resp}"
    );
    assert!(watch_resp.contains(": connected\n\n"), "{watch_resp}");
    assert!(watch_resp.contains(": ping\n\n"), "{watch_resp}");

    // Extract headers from handshake and verify ML-DSA-44 signature.
    let header_block = watch_resp.split("\r\n\r\n").next().unwrap();
    let find_hdr = |name: &str| -> String {
        header_block
            .lines()
            .find_map(|l| {
                let (k, v) = l.split_once(':')?;
                k.trim()
                    .eq_ignore_ascii_case(name)
                    .then(|| v.trim().to_owned())
            })
            .unwrap_or_default()
    };
    let got_instance = find_hdr(DESKTOP_FRONTEND_HEADER);
    let got_pk = find_hdr(DESKTOP_FRONTEND_KEY);
    let got_hs_proof = find_hdr(DESKTOP_FRONTEND_PROOF);
    assert_eq!(got_instance, expected_instance);
    assert_eq!(got_pk, expected_pk);
    let hs_payload = handshake_proof_payload(challenge, &got_instance);
    assert!(verify_proof(&got_pk, &hs_payload, &got_hs_proof));

    // 5. Proxied GET / injects overlay script & carries valid ML-DSA-44 proof.
    let html_challenge = "fedcba9876543210fedcba9876543210";
    let resp = h
        .client
        .get(h.url("/"))
        .header(DESKTOP_FRONTEND_HEADER, html_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let resp_inst = hdr(&resp, DESKTOP_FRONTEND_HEADER).to_owned();
    let resp_ct = hdr(&resp, header::CONTENT_TYPE).to_owned();
    let resp_sig = hdr(&resp, DESKTOP_FRONTEND_PROOF).to_owned();
    let html_bytes = resp.bytes().await.unwrap();
    let html_str = std::str::from_utf8(&html_bytes).unwrap();
    assert!(
        html_str.contains(r#"<script type="module" src="/__mixtape__/overlay.js"></script>"#),
        "{html_str}"
    );
    assert_eq!(resp_inst, expected_instance);
    let resp_payload = response_proof_payload(
        html_challenge,
        &resp_inst,
        "/",
        200,
        &resp_ct,
        &sha256_hex(&html_bytes),
    );
    assert!(verify_proof(&expected_pk, &resp_payload, &resp_sig));

    // 6. Optional Node.js `node:crypto` cross-verification against T3 Code's exact Electron verifier.
    if let Ok(output) = std::process::Command::new("node")
        .arg("-e")
        .arg(
            r"
            const c = require('node:crypto');
            const [pk, hsPayload, hsSig, rPayload, rSig, expectedFp] = process.argv.slice(1);
            try {
              const probe = c.generateKeyPairSync('ml-dsa-44');
              if (probe.publicKey.asymmetricKeyType !== 'ml-dsa-44') {
                console.error('Node ' + process.version + ' lacks ML-DSA-44 key type support');
                process.exit(42);
              }
            } catch (e) {
              console.error('Node ' + process.version + ' lacks ML-DSA-44 support: ' + e.message);
              process.exit(42);
            }
            const key = c.createPublicKey({ key: Buffer.from(pk, 'base64url'), format: 'der', type: 'spki' });
            if (key.asymmetricKeyType !== 'ml-dsa-44') throw new Error('wrong type: ' + key.asymmetricKeyType);
            const fp = c.createHash('sha256').update(pk).digest('hex').slice(0, 24).replace(/.{4}(?=.)/g, '$& ');
            if (fp !== expectedFp) throw new Error('fp mismatch: ' + fp + ' vs ' + expectedFp);
            if (!c.verify(null, Buffer.from(hsPayload, 'utf8'), key, Buffer.from(hsSig, 'base64url'))) {
              throw new Error('handshake verify failed');
            }
            if (!c.verify(null, Buffer.from(rPayload, 'utf8'), key, Buffer.from(rSig, 'base64url'))) {
              throw new Error('response verify failed');
            }
            console.log('NODE_ML_DSA_44_VERIFIED');
            ",
        )
        .arg(&expected_pk)
        .arg(String::from_utf8(hs_payload).unwrap())
        .arg(&got_hs_proof)
        .arg(String::from_utf8(resp_payload).unwrap())
        .arg(&resp_sig)
        .arg(&expected_fp)
        .output()
    {
        if output.status.code() == Some(42) {
            eprintln!(
                "skipping optional Node ML-DSA-44 cross-verification: {}",
                String::from_utf8_lossy(&output.stderr).trim()
            );
        } else {
            assert!(
                output.status.success(),
                "Node ML-DSA-44 verification failed: stdout={} stderr={}",
                String::from_utf8_lossy(&output.stdout),
                String::from_utf8_lossy(&output.stderr)
            );
            assert!(String::from_utf8_lossy(&output.stdout).contains("NODE_ML_DSA_44_VERIFIED"));
        }
    }

    // 7. Signed /__mixtape__/overlay.js embeds ephemeral token and exact loopback API base.
    let js_challenge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa";
    let js_resp = h
        .client
        .get(h.url(OVERLAY_SCRIPT_PATH))
        .header(DESKTOP_FRONTEND_HEADER, js_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(js_resp.status(), StatusCode::OK);
    let js_ct = hdr(&js_resp, header::CONTENT_TYPE).to_owned();
    let js_sig = hdr(&js_resp, DESKTOP_FRONTEND_PROOF).to_owned();
    let js_bytes = js_resp.bytes().await.unwrap();
    let js_text = std::str::from_utf8(&js_bytes).unwrap();
    assert!(js_text.contains(h.state.identity.api_token()));
    assert!(js_text.contains(&format!("http://127.0.0.1:{overlay_port}/__mixtape__/api")));
    assert!(!js_text.contains("__MIXTAPE_API_TOKEN__"));
    assert!(js_text.contains("-webkit-app-region: no-drag"));
    assert!(js_text.contains("app-region: no-drag"));
    assert!(js_text.contains("var(--mx-dock-top,"));
    assert!(js_text.contains("var(--mx-dock-right,"));
    assert!(js_text.contains("syncDockPosition"));
    assert!(js_text.contains("box-shadow: none;"));
    assert!(js_text.contains(r#"this.pill.classList.toggle("mx-hidden", open)"#));
    for color in [
        "#0A0A0C", "#FFF4DC", "#FF4436", "#FF8A1F", "#FFB800", "#3DBE7A", "#3EC6E0",
    ] {
        assert!(js_text.contains(color), "missing brand color {color}");
    }
    assert!(js_text.contains(r#"addEventListener("click""#));
    assert!(js_text.contains(OVERLAY_CORE_SCRIPT_PATH));
    assert!(js_text.contains(OVERLAY_FONT_PATH));
    assert!(js_text.contains("new FontFace("));
    assert!(js_text.contains("mx-reel-spin"));
    assert!(js_text.contains("mixtape-t3-pill-icon"));
    assert!(js_text.contains("Overlay settings"));
    assert!(!js_text.contains("mx-footer"));
    assert!(!js_text.contains(".innerHTML"));
    assert!(!js_text.contains("POS_KEY"));
    assert!(!js_text.contains("enablePillDrag"));
    assert!(!js_text.contains("restorePillPos"));
    assert!(verify_proof(
        &expected_pk,
        &response_proof_payload(
            js_challenge,
            &expected_instance,
            OVERLAY_SCRIPT_PATH,
            200,
            &js_ct,
            &sha256_hex(&js_bytes)
        ),
        &js_sig
    ));

    // 7a. Signed /__mixtape__/overlay-core.js serves the shared non-DOM ES module with ML-DSA-44
    //     proof, zero embedded API token, zero DOM/innerHTML usage, and strict access gating.
    let core_challenge = "cccccccccccccccccccccccccccccccc";
    let core_resp = h
        .client
        .get(h.url(OVERLAY_CORE_SCRIPT_PATH))
        .header(DESKTOP_FRONTEND_HEADER, core_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(core_resp.status(), StatusCode::OK);
    let core_ct = hdr(&core_resp, header::CONTENT_TYPE).to_owned();
    assert_eq!(core_ct, "application/javascript; charset=utf-8");
    assert_eq!(hdr(&core_resp, header::X_CONTENT_TYPE_OPTIONS), "nosniff");
    assert_eq!(
        hdr(&core_resp, "cross-origin-resource-policy"),
        "same-origin"
    );
    let core_sig = hdr(&core_resp, DESKTOP_FRONTEND_PROOF).to_owned();
    let core_bytes = core_resp.bytes().await.unwrap();
    let core_text = std::str::from_utf8(&core_bytes).unwrap();
    assert!(core_text.contains("export function createOverlayClient"));
    assert!(core_text.contains("export function createOverlayCache"));
    assert!(core_text.contains("export function parseOverlaySession"));
    assert!(core_text.contains("/open-hub"));
    assert!(core_text.contains("/review/bring-in"));
    assert!(core_text.contains("/skills/import-github"));
    assert!(!core_text.contains(h.state.identity.api_token()));
    assert!(!core_text.contains(".innerHTML"));
    assert!(!core_text.contains("window."));
    assert!(!core_text.contains("document."));
    assert!(verify_proof(
        &expected_pk,
        &response_proof_payload(
            core_challenge,
            &expected_instance,
            OVERLAY_CORE_SCRIPT_PATH,
            200,
            &core_ct,
            &sha256_hex(&core_bytes)
        ),
        &core_sig
    ));

    let core_same_origin = h
        .client
        .get(h.url(OVERLAY_CORE_SCRIPT_PATH))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(core_same_origin.status(), StatusCode::OK);
    assert_eq!(
        h.client
            .get(h.url(OVERLAY_CORE_SCRIPT_PATH))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        h.client
            .get(h.url(OVERLAY_CORE_SCRIPT_PATH))
            .header("sec-fetch-site", "cross-site")
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        h.client
            .get(h.url(OVERLAY_CORE_SCRIPT_PATH))
            .header(header::HOST, "evil.example:47391")
            .header(DESKTOP_FRONTEND_HEADER, core_challenge)
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );

    // 7b. Signed /__mixtape__/fonts/alfa-slab-one.woff2 serves font/woff2 with ML-DSA-44 proof
    //     and blocks requests lacking challenge + same-origin.
    let font_challenge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
    let font_resp = h
        .client
        .get(h.url(OVERLAY_FONT_PATH))
        .header(DESKTOP_FRONTEND_HEADER, font_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(font_resp.status(), StatusCode::OK);
    let font_ct = hdr(&font_resp, header::CONTENT_TYPE).to_owned();
    assert_eq!(font_ct, "font/woff2");
    assert_eq!(hdr(&font_resp, header::X_CONTENT_TYPE_OPTIONS), "nosniff");
    assert_eq!(
        hdr(&font_resp, "cross-origin-resource-policy"),
        "same-origin"
    );
    let font_sig = hdr(&font_resp, DESKTOP_FRONTEND_PROOF).to_owned();
    let font_bytes = font_resp.bytes().await.unwrap();
    assert!(
        font_bytes.starts_with(b"wOF2"),
        "expected WOFF2 magic header, got {:?}",
        &font_bytes[..font_bytes.len().min(4)]
    );
    assert!(verify_proof(
        &expected_pk,
        &response_proof_payload(
            font_challenge,
            &expected_instance,
            OVERLAY_FONT_PATH,
            200,
            &font_ct,
            &sha256_hex(&font_bytes)
        ),
        &font_sig
    ));

    let font_same_origin = h
        .client
        .get(h.url(OVERLAY_FONT_PATH))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(font_same_origin.status(), StatusCode::OK);
    assert_eq!(hdr(&font_same_origin, header::CONTENT_TYPE), "font/woff2");
    assert!(font_same_origin.bytes().await.unwrap().starts_with(b"wOF2"));

    assert_eq!(
        h.client
            .get(h.url(OVERLAY_FONT_PATH))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        h.client
            .get(h.url(OVERLAY_FONT_PATH))
            .header("sec-fetch-site", "cross-site")
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        h.client
            .get(h.url(OVERLAY_FONT_PATH))
            .header(header::HOST, "evil.example:47391")
            .header(DESKTOP_FRONTEND_HEADER, font_challenge)
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );

    // 8. Static assets pass through signed without HTML injection.
    let asset = h
        .client
        .get(h.url("/assets/app.js"))
        .header(DESKTOP_FRONTEND_HEADER, js_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(asset.status(), StatusCode::OK);
    assert_eq!(asset.text().await.unwrap(), "console.log('stock-t3');");

    // 9. Non-GET on non-API paths & dev-proxied prefixes are rejected (404/405).
    for (method, path) in [
        (reqwest::Method::POST, "/"),
        (reqwest::Method::PUT, "/assets/app.js"),
        (reqwest::Method::DELETE, OVERLAY_SCRIPT_PATH),
        (reqwest::Method::DELETE, OVERLAY_CORE_SCRIPT_PATH),
    ] {
        let r = h.client.request(method, h.url(path)).send().await.unwrap();
        assert!(
            matches!(
                r.status(),
                StatusCode::NOT_FOUND | StatusCode::METHOD_NOT_ALLOWED
            ),
            "expected 404/405 for {path}, got {}",
            r.status()
        );
    }
    for dev_path in ["/api/threads", "/oauth/callback", "/ws", "/mcp/foo"] {
        let r = h.client.get(h.url(dev_path)).send().await.unwrap();
        assert_eq!(r.status(), StatusCode::NOT_FOUND, "{dev_path}");
    }

    // 10. Dynamic server-runtime.json reload when stock T3 restarts on a new port.
    let upstream_router_v2 = Router::new().route(
        "/",
        get(|| async {
            (
                [(header::CONTENT_TYPE, "text/html")],
                "<html><body>RELOADED-T3</body></html>",
            )
        }),
    );
    let (upstream_port_v2, _up_handle_v2) = spawn_router(upstream_router_v2).await;
    // Wait briefly so filesystem mtime advances cleanly.
    tokio::time::sleep(Duration::from_millis(20)).await;
    std::fs::write(
        &runtime_file,
        format!(r#"{{"origin":"http://127.0.0.1:{upstream_port_v2}"}}"#),
    )
    .unwrap();
    // Force cache check via reload / mtime change.
    let _ = h.state.upstream.reload();
    let v2_html = h
        .client
        .get(h.url("/"))
        .send()
        .await
        .unwrap()
        .text()
        .await
        .unwrap();
    assert!(v2_html.contains("RELOADED-T3"), "{v2_html}");
    assert!(v2_html.contains(OVERLAY_SCRIPT_PATH), "{v2_html}");
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn api_enforces_host_origin_bearer_and_bridges_to_gateway_mcp() {
    let h = OverlayHarness::spawn_api().await;
    let bearer = format!("Bearer {}", h.token);

    // 1. Production Electron `stripDesktopOriginHeaders` path:
    //    `Origin` and `Sec-Fetch-*` stripped on validated loopback `Host`.
    // 1a. Stripped-origin OPTIONS preflight with Access-Control-Request-Method -> 204 + ACAO: t3code://app.
    let stripped_preflight = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .header(header::ACCESS_CONTROL_REQUEST_HEADERS, "authorization")
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_preflight.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        hdr(&stripped_preflight, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_ORIGIN
    );
    assert_eq!(
        hdr(&stripped_preflight, header::ACCESS_CONTROL_MAX_AGE),
        "600"
    );
    assert_eq!(
        hdr(&stripped_preflight, header::VARY),
        "Origin, Access-Control-Request-Private-Network"
    );

    // 1b. Stripped-origin OPTIONS with PNA header echoes Access-Control-Allow-Private-Network: true.
    let stripped_pna = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .header("access-control-request-private-network", "true")
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_pna.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        hdr(&stripped_pna, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_ORIGIN
    );
    assert_eq!(
        hdr(&stripped_pna, "access-control-allow-private-network"),
        "true"
    );

    // 1c. Stripped-origin OPTIONS WITHOUT Access-Control-Request-Method -> 403, no CORS headers.
    let bare_options = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .send()
        .await
        .unwrap();
    assert_eq!(bare_options.status(), StatusCode::FORBIDDEN);
    assert!(!has_hdr(&bare_options, header::ACCESS_CONTROL_ALLOW_ORIGIN));

    // 1d. Stripped-origin GET WITH valid Bearer -> 200 + ACAO: t3code://app.
    let stripped_get_ok = h
        .client
        .get(h.api_url("/status"))
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_get_ok.status(), StatusCode::OK);
    assert_eq!(
        hdr(&stripped_get_ok, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_ORIGIN
    );

    // 1e. Stripped-origin GET WITHOUT Bearer -> 401 + ACAO: t3code://app.
    let stripped_get_no_auth = h.client.get(h.api_url("/status")).send().await.unwrap();
    assert_eq!(stripped_get_no_auth.status(), StatusCode::UNAUTHORIZED);
    assert_eq!(
        hdr(&stripped_get_no_auth, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_ORIGIN
    );

    // 2. Wrong Origin -> 403, no CORS header (both GET and OPTIONS).
    let bad_origin = h
        .client
        .get(h.api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap();
    assert_eq!(bad_origin.status(), StatusCode::FORBIDDEN);
    assert!(!has_hdr(&bad_origin, header::ACCESS_CONTROL_ALLOW_ORIGIN));

    let bad_origin_options = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_origin_options.status(), StatusCode::FORBIDDEN);
    assert!(!has_hdr(
        &bad_origin_options,
        header::ACCESS_CONTROL_ALLOW_ORIGIN
    ));

    // 3. Wrong Host -> 403.
    let bad_host = h
        .authed(reqwest::Method::GET, "/status")
        .header(header::HOST, "evil.example:47391")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host.status(), StatusCode::FORBIDDEN);

    // 4. Missing or wrong Bearer token -> 401.
    let no_token = h
        .client
        .get(h.api_url("/status"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .send()
        .await
        .unwrap();
    assert_eq!(no_token.status(), StatusCode::UNAUTHORIZED);

    let wrong_token = h
        .client
        .get(h.api_url("/status"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, "Bearer wrong-token")
        .send()
        .await
        .unwrap();
    assert_eq!(wrong_token.status(), StatusCode::UNAUTHORIZED);

    // 5. OPTIONS preflight returns exact validated Origin (never `*`), Vary, and PNA when requested.
    let preflight = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/skills"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .send()
        .await
        .unwrap();
    assert_eq!(preflight.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        hdr(&preflight, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_ORIGIN
    );
    assert!(!has_hdr(&preflight, "access-control-allow-private-network"));
    assert_eq!(
        hdr(&preflight, header::VARY),
        "Origin, Access-Control-Request-Private-Network"
    );
    let allowed_hdrs = hdr(&preflight, header::ACCESS_CONTROL_ALLOW_HEADERS);
    assert!(allowed_hdrs.contains("Authorization"));
    assert!(allowed_hdrs.contains("Content-Type"));

    // 5b. Chromium/Electron Private Network Access preflight on t3code://app and t3code-dev://app.
    for allowed in [T3_DESKTOP_ORIGIN, T3_DESKTOP_DEV_ORIGIN] {
        let pna = h
            .client
            .request(reqwest::Method::OPTIONS, h.api_url("/status"))
            .header(header::ORIGIN, allowed)
            .header("access-control-request-private-network", "true")
            .send()
            .await
            .unwrap();
        assert_eq!(pna.status(), StatusCode::NO_CONTENT, "{allowed}");
        assert_eq!(hdr(&pna, header::ACCESS_CONTROL_ALLOW_ORIGIN), allowed);
        assert_eq!(hdr(&pna, "access-control-allow-private-network"), "true");
        assert_eq!(
            hdr(&pna, header::VARY),
            "Origin, Access-Control-Request-Private-Network"
        );
    }

    // 5c. Disallowed Origin with PNA header is still strictly rejected (403) with no CORS/PNA headers.
    let evil_pna = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header("access-control-request-private-network", "true")
        .send()
        .await
        .unwrap();
    assert_eq!(evil_pna.status(), StatusCode::FORBIDDEN);
    assert!(!has_hdr(&evil_pna, header::ACCESS_CONTROL_ALLOW_ORIGIN));
    assert!(!has_hdr(&evil_pna, "access-control-allow-private-network"));

    // 5d. t3code-dev://app is accepted for authenticated API calls.
    let dev_status = h
        .client
        .get(h.api_url("/status"))
        .header(header::ORIGIN, T3_DESKTOP_DEV_ORIGIN)
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap();
    assert_eq!(dev_status.status(), StatusCode::OK);
    assert_eq!(
        hdr(&dev_status, header::ACCESS_CONTROL_ALLOW_ORIGIN),
        T3_DESKTOP_DEV_ORIGIN
    );

    // 5e. Same-origin non-OPTIONS requests without Origin succeed when Sec-Fetch-Site: same-origin
    //     and Bearer token both pass (with no ACAO header), and still require Bearer auth.
    let same_origin_ok = h
        .client
        .get(h.api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_ok.status(), StatusCode::OK);
    assert!(!has_hdr(
        &same_origin_ok,
        header::ACCESS_CONTROL_ALLOW_ORIGIN
    ));

    let same_origin_no_token = h
        .client
        .get(h.api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_no_token.status(), StatusCode::UNAUTHORIZED);

    for sfs in ["cross-site", "same-site", "none"] {
        let disallowed_sfs = h
            .client
            .get(h.api_url("/status"))
            .header("sec-fetch-site", sfs)
            .header(header::AUTHORIZATION, &bearer)
            .send()
            .await
            .unwrap();
        assert_eq!(disallowed_sfs.status(), StatusCode::FORBIDDEN, "{sfs}");
        assert!(!has_hdr(
            &disallowed_sfs,
            header::ACCESS_CONTROL_ALLOW_ORIGIN
        ));
    }

    let options_no_origin = h
        .client
        .request(reqwest::Method::OPTIONS, h.api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .send()
        .await
        .unwrap();
    assert_eq!(options_no_origin.status(), StatusCode::FORBIDDEN);
    assert!(!has_hdr(
        &options_no_origin,
        header::ACCESS_CONTROL_ALLOW_ORIGIN
    ));

    // 6. Valid Origin: t3code://app + Bearer token -> full CRUD & read-only checks.
    let status = h.get_json("/status").await;
    assert_eq!(status["state"], "synced");
    assert_eq!(status["release"], 12);
    assert_eq!(status["review_count"], 0);

    // Skills list, read, upsert (valid + secret refusal), delete.
    let skills: Value = h
        .client
        .get(h.api_url("/skills"))
        .header(header::ORIGIN, format!("http://127.0.0.1:{}", h.port))
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(skills["count"], 1);

    let skill = h.get_json("/skills/private/deploy").await;
    assert_eq!(skill["name"], "deploy");

    assert_eq!(
        h.put_json(
            "/skills/private/deploy",
            &json!({ "content": "# Updated skill\n" })
        )
        .await
        .status(),
        StatusCode::OK
    );

    // Secret refusal surfaces cleanly as 422.
    assert_eq!(
        h.put_json(
            "/skills/private/deploy",
            &json!({ "content": "key = sk-secret-token" })
        )
        .await
        .status(),
        StatusCode::UNPROCESSABLE_ENTITY
    );

    assert_eq!(
        h.delete_api("/skills/private/deploy").await.status(),
        StatusCode::OK
    );

    // Memory list, read, upsert.
    let mem = h.get_json("/memory").await;
    assert_eq!(mem["count"], 1);
    assert_eq!(
        h.put_json(
            "/memory/memory/notes.md",
            &json!({ "content": "# Updated note\n" })
        )
        .await
        .status(),
        StatusCode::OK
    );

    // Instructions list, read, upsert.
    assert_eq!(
        h.put_json(
            "/instructions/global/AGENTS.md",
            &json!({ "content": "# Updated rules\n" })
        )
        .await
        .status(),
        StatusCode::OK
    );

    // Hooks & MCP are read-only and include Hub deep-links.
    let hooks = h.get_json("/hooks").await;
    assert_eq!(hooks["count"], 1);
    assert!(hooks["hub_url"].as_str().unwrap().ends_with("/hooks"));

    assert_eq!(
        h.put_json("/hooks/global/guard", &json!({ "content": "nope" }))
            .await
            .status(),
        StatusCode::METHOD_NOT_ALLOWED
    );

    let mcp = h.get_json("/mcp").await;
    assert!(mcp["hub_url"].as_str().unwrap().ends_with("/mcp"));

    // Sync trigger endpoint works cleanly.
    let sync_res: Value = h
        .authed(reqwest::Method::POST, "/sync")
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(sync_res["triggered"], true);
}

#[test]
fn canonical_fingerprint_matches_t3_code_format() {
    let fp = crypto::compute_fingerprint("test-public-key");
    assert_eq!(fp.len(), 29);
    assert!(fp.chars().all(|c| c.is_ascii_hexdigit() || c == ' '));
    assert_eq!(fp.split(' ').count(), 6);
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn rev30_security_hardening_overlay_js_paths_streaming_encoding_spa_and_api_params() {
    use std::sync::atomic::{AtomicUsize, Ordering};

    let upstream_hits = Arc::new(AtomicUsize::new(0));
    let hits_clone = Arc::clone(&upstream_hits);
    let upstream_router = Router::new()
        .route(
            "/threads/123",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                    "<!doctype html><html><body><div id=\"spa\">Thread 123</div></body></html>",
                )
            }),
        )
        .route(
            "/fragment",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                    "<div>partial fragment</div>",
                )
            }),
        )
        .route(
            "/gzipped",
            get(|| async {
                (
                    [
                        (header::CONTENT_TYPE, "text/plain"),
                        (header::CONTENT_ENCODING, "gzip"),
                    ],
                    b"\x1f\x8b\x08\x00fake-gzip".to_vec(),
                )
            }),
        )
        .route(
            "/too-big-cl",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "application/octet-stream")],
                    vec![b'A'; 4096],
                )
            }),
        )
        .route(
            "/too-big-stream",
            get(|| async {
                struct ChanBody {
                    rx: tokio::sync::mpsc::Receiver<Result<axum::body::Bytes, std::io::Error>>,
                }
                impl http_body::Body for ChanBody {
                    type Data = axum::body::Bytes;
                    type Error = std::io::Error;
                    fn poll_frame(
                        mut self: std::pin::Pin<&mut Self>,
                        cx: &mut std::task::Context<'_>,
                    ) -> std::task::Poll<Option<Result<http_body::Frame<Self::Data>, Self::Error>>>
                    {
                        self.rx
                            .poll_recv(cx)
                            .map(|opt| opt.map(|res| res.map(http_body::Frame::data)))
                    }
                }
                // Chunked response without Content-Length exceeding 2048 bytes.
                let (tx, rx) =
                    tokio::sync::mpsc::channel::<Result<axum::body::Bytes, std::io::Error>>(4);
                tokio::spawn(async move {
                    for _ in 0..8 {
                        if tx
                            .send(Ok(axum::body::Bytes::from(vec![b'B'; 512])))
                            .await
                            .is_err()
                        {
                            break;
                        }
                    }
                });
                (
                    [(header::CONTENT_TYPE, "application/octet-stream")],
                    axum::body::Body::new(ChanBody { rx }),
                )
            }),
        )
        .fallback(move || {
            let hits = Arc::clone(&hits_clone);
            async move {
                hits.fetch_add(1, Ordering::SeqCst);
                (StatusCode::OK, "SHOULD_NOT_BE_REACHED")
            }
        });
    let (upstream_port, _up_handle) = spawn_router(upstream_router).await;
    let h = OverlayHarness::spawn_with_gateway(
        |_, _| {},
        |_, port| UpstreamOrigin::fixed(&format!("http://127.0.0.1:{upstream_port}"), port),
        |s| {
            s.max_bytes = 2048;
            s.startup_retry_budget = Duration::ZERO;
        },
    )
    .await;

    // 1. overlay.js rejects bad Host and cross-origin/missing-header requests without leaking token.
    let bad_host_js = h
        .client
        .get(h.url(OVERLAY_SCRIPT_PATH))
        .header(header::HOST, "evil.example:47391")
        .header(DESKTOP_FRONTEND_HEADER, "0123456789abcdef0123456789abcdef")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host_js.status(), StatusCode::FORBIDDEN);
    assert!(!bad_host_js.text().await.unwrap().contains(&h.token));

    let cross_site_js = h
        .client
        .get(h.url(OVERLAY_SCRIPT_PATH))
        .header("sec-fetch-site", "cross-site")
        .send()
        .await
        .unwrap();
    assert_eq!(cross_site_js.status(), StatusCode::FORBIDDEN);
    assert_eq!(
        hdr(&cross_site_js, "cross-origin-resource-policy"),
        "same-origin"
    );
    assert_eq!(
        hdr(&cross_site_js, header::X_CONTENT_TYPE_OPTIONS),
        "nosniff"
    );
    assert!(!cross_site_js.text().await.unwrap().contains(&h.token));

    let bare_js = h
        .client
        .get(h.url(OVERLAY_SCRIPT_PATH))
        .send()
        .await
        .unwrap();
    assert_eq!(bare_js.status(), StatusCode::FORBIDDEN);
    assert!(!bare_js.text().await.unwrap().contains(&h.token));

    // Same-origin fetch succeeds with CORP + nosniff.
    let same_origin_js = h
        .client
        .get(h.url(OVERLAY_SCRIPT_PATH))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_js.status(), StatusCode::OK);
    assert_eq!(
        hdr(&same_origin_js, "cross-origin-resource-policy"),
        "same-origin"
    );
    assert_eq!(
        hdr(&same_origin_js, header::X_CONTENT_TYPE_OPTIONS),
        "nosniff"
    );
    assert!(same_origin_js.text().await.unwrap().contains(&h.token));

    // Bad Host is also rejected on / and /@t3code/desktop-frontend.
    assert_eq!(
        h.client
            .get(h.url("/threads/123"))
            .header(header::HOST, "evil.example:47391")
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        h.client
            .get(h.url(DESKTOP_FRONTEND_WATCH_PATH))
            .header(header::HOST, "evil.example:47391")
            .header(DESKTOP_FRONTEND_HEADER, "0123456789abcdef0123456789abcdef")
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );

    // 2. Path-normalization bypass attempts (sent raw over TCP so reqwest doesn't pre-normalize).
    for raw_target in [
        "/x/../api/threads",
        "//api/threads",
        "/%61pi/threads",
        "/%2e%2e/api/threads",
        "/foo\\bar",
    ] {
        let mut s = tokio::net::TcpStream::connect(("127.0.0.1", h.port))
            .await
            .unwrap();
        let req = format!(
            "GET {raw_target} HTTP/1.1\r\nHost: 127.0.0.1:{}\r\nConnection: close\r\n\r\n",
            h.port
        );
        s.write_all(req.as_bytes()).await.unwrap();
        let mut resp = Vec::new();
        s.read_to_end(&mut resp).await.unwrap();
        let status_line = String::from_utf8_lossy(&resp)
            .lines()
            .next()
            .unwrap_or("")
            .to_owned();
        assert!(
            status_line.contains(" 400 ") || status_line.contains(" 404 "),
            "expected 400/404 for {raw_target}, got {status_line}"
        );
    }
    assert_eq!(
        upstream_hits.load(Ordering::SeqCst),
        0,
        "bypass paths must never reach upstream"
    );

    // 3. Oversized responses (Content-Length and chunked stream) fail closed with 502.
    for path in ["/too-big-cl", "/too-big-stream"] {
        let r = h.client.get(h.url(path)).send().await.unwrap();
        assert_eq!(r.status(), StatusCode::BAD_GATEWAY, "{path}");
    }

    // 4. Non-identity Content-Encoding from upstream fails closed with 502.
    assert_eq!(
        h.client
            .get(h.url("/gzipped"))
            .send()
            .await
            .unwrap()
            .status(),
        StatusCode::BAD_GATEWAY
    );

    // 5. Deep SPA HTML route receives injected overlay script; fragment without </body> is untouched.
    let spa = h.client.get(h.url("/threads/123")).send().await.unwrap();
    assert_eq!(spa.status(), StatusCode::OK);
    let spa_html = spa.text().await.unwrap();
    assert!(spa_html.contains("Thread 123"));
    assert!(spa_html.contains(OVERLAY_SCRIPT_PATH));

    let frag = h.client.get(h.url("/fragment")).send().await.unwrap();
    assert_eq!(frag.status(), StatusCode::OK);
    assert!(!frag.text().await.unwrap().contains(OVERLAY_SCRIPT_PATH));

    // 6. Local API path-parameter validation rejects traversal/control/backslash with 400 before gateway.
    for bad_api in [
        "/skills/private/deploy?file=../secret",
        "/skills/private/bad%5Cname",
        "/memory/notes%2F..%2Fsecret",
        "/instructions/global/AGENTS%5Cmd",
    ] {
        let r = h
            .authed(reqwest::Method::GET, bad_api)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_REQUEST, "{bad_api}");
    }
    assert!(
        h.gw_log.as_ref().unwrap().calls.lock().unwrap().is_empty(),
        "invalid API params must be rejected locally before hitting gateway"
    );
}

#[tokio::test]
async fn proxy_startup_retry_waits_for_delayed_upstream() {
    // 1. Temporarily closed port that binds ~150ms later succeeds with 200 OK instead of 502.
    let probe = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let delayed_port = probe.local_addr().unwrap().port();
    drop(probe);

    let h = OverlayHarness::spawn(
        |root, _| {
            let runtime_file = root.join(".t3/userdata/server-runtime.json");
            std::fs::create_dir_all(runtime_file.parent().unwrap()).unwrap();
            std::fs::write(
                &runtime_file,
                format!(r#"{{"origin":"http://127.0.0.1:{delayed_port}"}}"#),
            )
            .unwrap();
        },
        |root, port| {
            UpstreamOrigin::from_runtime_path(root.join(".t3/userdata/server-runtime.json"), port)
        },
        |s| s.startup_retry_budget = Duration::from_secs(2),
    )
    .await;

    // Bind the upstream listener after ~150ms (simulating T3 Code's backend starting up).
    let delayed_task = tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(150)).await;
        let up_listener = tokio::net::TcpListener::bind(("127.0.0.1", delayed_port))
            .await
            .unwrap();
        let up_router = Router::new().route(
            "/",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                    "<html><body>DELAYED-T3-READY</body></html>",
                )
            }),
        );
        let _ = axum::serve(up_listener, up_router).await;
    });

    let resp = h.client.get(h.url("/")).send().await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body = resp.text().await.unwrap();
    assert!(body.contains("DELAYED-T3-READY"), "{body}");
    assert!(body.contains(OVERLAY_SCRIPT_PATH), "{body}");
    delayed_task.abort();
}

#[tokio::test]
async fn proxy_startup_retry_handles_late_runtime_json_and_zero_budget() {
    // 1. Missing server-runtime.json that appears ~150ms later succeeds with 200 OK.
    let h = OverlayHarness::spawn(
        |_, _| {},
        |root, port| {
            UpstreamOrigin::from_runtime_path(root.join(".t3/userdata/server-runtime.json"), port)
        },
        |s| s.startup_retry_budget = Duration::from_secs(2),
    )
    .await;
    let runtime_file = h.paths.home.join(".t3/userdata/server-runtime.json");

    let delayed_file_task = tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(150)).await;
        let up_router = Router::new().route(
            "/",
            get(|| async {
                (
                    [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
                    "<html><body>LATE-RUNTIME-JSON</body></html>",
                )
            }),
        );
        let (up_port, _up_handle) = spawn_router(up_router).await;
        std::fs::create_dir_all(runtime_file.parent().unwrap()).unwrap();
        std::fs::write(
            &runtime_file,
            format!(r#"{{"origin":"http://127.0.0.1:{up_port}"}}"#),
        )
        .unwrap();
        std::future::pending::<()>().await;
    });

    let resp = h.client.get(h.url("/")).send().await.unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    assert!(resp.text().await.unwrap().contains("LATE-RUNTIME-JSON"));
    delayed_file_task.abort();

    // 2. Zero retry budget returns 502 immediately on dead upstream.
    let h2 = OverlayHarness::spawn(
        |_, _| {},
        |_, port| UpstreamOrigin::fixed("http://127.0.0.1:1", port),
        |s| s.startup_retry_budget = Duration::ZERO,
    )
    .await;
    assert_eq!(
        h2.client.get(h2.url("/")).send().await.unwrap().status(),
        StatusCode::BAD_GATEWAY
    );
}

#[tokio::test]
async fn proxy_startup_retry_aborts_promptly_on_shutdown() {
    let h = OverlayHarness::spawn(
        |_, _| {},
        |_, port| UpstreamOrigin::fixed("http://127.0.0.1:1", port),
        |s| s.startup_retry_budget = Duration::from_secs(10),
    )
    .await;
    let shutdown_tx = h.state.shutdown_tx.clone();

    let started = tokio::time::Instant::now();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(60)).await;
        let _ = shutdown_tx.send(());
    });
    let resp = h.client.get(h.url("/")).send().await.unwrap();
    assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
    assert!(
        started.elapsed() < Duration::from_secs(2),
        "shutdown should interrupt startup retry promptly, took {:?}",
        started.elapsed()
    );
}

#[tokio::test]
async fn power_up_skills_github_import_agents_and_placement_validation_and_bridging() {
    let h = OverlayHarness::spawn_api().await;

    // 1. GitHub import rejects non-GitHub URLs, traversal, and unknown fields before hitting gateway.
    for bad in [
        json!({ "repo": "https://evil.example/a/b" }),
        json!({ "repo": "../escape/repo" }),
        json!({ "repo": "owner/repo", "git_ref": "main..evil" }),
        json!({ "repo": "owner/repo", "names": ["../bad"] }),
        json!({ "repo": "owner/repo", "extra": "nope" }),
    ] {
        let r = h.post_json("/skills/import-github", &bad).await;
        assert!(
            matches!(
                r.status(),
                StatusCode::BAD_REQUEST | StatusCode::UNPROCESSABLE_ENTITY
            ),
            "expected 400/422 for {bad}, got {}",
            r.status()
        );
    }
    assert!(h.gw_log.as_ref().unwrap().calls.lock().unwrap().is_empty());

    // Valid GitHub import bridges cleanly to add_skill_from_github.
    let gh_ok = h
        .post_json(
            "/skills/import-github",
            &json!({
                "repo": "owner/skills-repo",
                "git_ref": "main",
                "target": "private",
                "names": ["alpha", "beta"]
            }),
        )
        .await;
    assert_eq!(gh_ok.status(), StatusCode::OK);
    let gh_json: Value = gh_ok.json().await.unwrap();
    assert_eq!(gh_json["ok"], true);
    assert_eq!(gh_json["repo"], "owner/skills-repo");

    // 2. /skills/{scope}/{name}/agents rejects unknown/host agents and bridges valid toggles.
    assert_eq!(
        h.post_json(
            "/skills/private/deploy/agents",
            &json!({ "on": false, "agent": "t3" })
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );

    let toggle_all = h
        .post_json("/skills/private/deploy/agents", &json!({ "on": false }))
        .await;
    assert_eq!(toggle_all.status(), StatusCode::OK);
    let toggle_all_json: Value = toggle_all.json().await.unwrap();
    assert_eq!(toggle_all_json["on"], false);
    assert!(toggle_all_json["agent"].is_null());

    let toggle_one = h
        .post_json(
            "/skills/private/deploy/agents",
            &json!({ "on": true, "agent": "codex" }),
        )
        .await;
    assert_eq!(toggle_one.status(), StatusCode::OK);
    let toggle_one_json: Value = toggle_one.json().await.unwrap();
    assert_eq!(toggle_one_json["agent"], "codex");

    // 3. /skills/{scope}/{name}/placement validates inputs and handles both set and null clear.
    assert_eq!(
        h.post_json("/skills/private/deploy/placement", &json!({}))
            .await
            .status(),
        StatusCode::BAD_REQUEST
    );
    assert_eq!(
        h.post_json(
            "/skills/private/deploy/placement",
            &json!({ "only_projects": ["../escape"] })
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );

    let set_projects = h
        .post_json(
            "/skills/private/deploy/placement",
            &json!({ "only_projects": ["mixtape", "docs"] }),
        )
        .await;
    assert_eq!(set_projects.status(), StatusCode::OK);
    let set_projects_json: Value = set_projects.json().await.unwrap();
    assert_eq!(
        set_projects_json["only_projects"],
        json!(["mixtape", "docs"])
    );

    assert_eq!(
        h.post_json(
            "/skills/private/deploy/placement",
            &json!({ "only_projects": null })
        )
        .await
        .status(),
        StatusCode::OK
    );
    let calls = h.gw_log.as_ref().unwrap().calls.lock().unwrap();
    let last_call = calls.last().unwrap();
    assert_eq!(last_call.0, "set_skill_placement");
    assert_eq!(last_call.1.get("only_projects"), Some(&Value::Null));
}

#[tokio::test]
async fn power_up_review_merges_hub_items_and_local_problems_and_brings_in() {
    let h = OverlayHarness::spawn_with_gateway(
        |_, paths| {
            // Seed a real pinned-machine notice alongside benign requires-skips in last-update.json.
            LastUpdate {
                number: 12,
                at: 1_700_000_000,
                summary: vec![],
                lines: vec![],
                problems: vec![
                    "MCP server optional-tool isn't set up on this machine: a path it requires is missing"
                        .to_owned(),
                    "skill apple-release skipped here: requires xcodebuild (not installed)".to_owned(),
                    "MCP server cua-driver is pinned to this machine, but a path it requires is missing"
                        .to_owned(),
                ],
            }
            .save(&paths.last_update)
            .unwrap();
        },
        |_, p| UpstreamOrigin::fixed("http://127.0.0.1:1", p),
        |_| {},
    )
    .await;

    // /status reports honest review_count >= local problems and state == needs_attention.
    let status = h.get_json("/status").await;
    assert_eq!(status["state"], "needs_attention");
    assert_eq!(status["review_count"], 1);
    assert_eq!(status["problems"].as_array().unwrap().len(), 1);
    assert_ne!(status["agents"].as_array().unwrap().len(), 0);

    // /review merges hub's 2 items + 1 local machine notice -> 3 items total, 1 bring_in.
    let review = h.get_json("/review").await;
    assert_eq!(review["count"], 3);
    assert_eq!(review["can_bring_in"], 1);
    let items = review["items"].as_array().unwrap();
    assert!(items.iter().any(|it| it["id"] == "skill:handcrafted"));
    assert!(items.iter().any(|it| {
        it["kind"] == "local-notice"
            && it["hub_path"] == "/mcp"
            && it["title"]
                .as_str()
                .is_some_and(|t| t.contains("cua-driver"))
    }));

    // /review/bring-in validates empty/malformed ids before hitting gateway.
    for bad in [
        json!({}),
        json!({ "ids": ["../bad"] }),
        json!({ "ids": ["no-colon-id"] }),
    ] {
        assert_eq!(
            h.post_json("/review/bring-in", &bad).await.status(),
            StatusCode::BAD_REQUEST,
            "{bad}"
        );
    }

    // Valid 1-click bring-in bridges cleanly to `bring_in`.
    let brought = h
        .post_json_value("/review/bring-in", &json!({ "ids": ["skill:handcrafted"] }))
        .await;
    assert_eq!(brought["brought_in"], json!(["skill:handcrafted"]));
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn power_up_open_hub_validates_paths_falls_back_to_web_and_focuses_desktop_socket() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let spawn_open_hub = |desktop_cfg: DesktopOpenConfig| {
        let p = paths.clone();
        OverlayHarness::spawn_on_paths(
            p,
            |port| UpstreamOrigin::fixed("http://127.0.0.1:1", port),
            |s| {
                s.gateway_override = Some((
                    "https://hub.example.test".to_owned(),
                    Zeroizing::new("atg_test_gateway_token".to_owned()),
                ));
                s.desktop_open_override = Some(desktop_cfg);
            },
        )
    };

    // 1. Web fallback when no desktop socket or binary exists.
    let h = spawn_open_hub(DesktopOpenConfig {
        socket_candidates: vec![tmp.path().join("missing.sock")],
        binary_candidates: vec![tmp.path().join("missing-bin")],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    })
    .await;

    // Path traversal, protocol-relative, absolute URL, backslash, whitespace, `#`,
    // control chars, and encoded sequences -> 400.
    for bad_path in [
        "https://evil.example/skills",
        "//evil.example/skills",
        "/skills/../secret",
        "/skills/./secret",
        "/skills\\evil",
        "/skills\nopen /evil",
        "/skills foo",
        "/skills\tbar",
        "/skills#fragment",
        "/skills/%2e%2e/secret",
        "/skills/%2fsecret",
        "/skills/%5csecret",
        "/skills/%00secret",
        "/skills/%0aopen",
        "/skills/%0dopen",
        "/skills/%252e",
        "skills",
    ] {
        assert_eq!(
            h.post_json("/open-hub", &json!({ "path": bad_path }))
                .await
                .status(),
            StatusCode::BAD_REQUEST,
            "{bad_path}"
        );
    }

    // Valid relative path falls back to web URL when desktop isn't present.
    let web_res = h
        .post_json_value("/open-hub", &json!({ "path": "/skills" }))
        .await;
    assert_eq!(web_res["opened"], "web");
    assert_eq!(web_res["url"], "https://hub.example.test/skills");

    // 2. Unix socket safety: symlinked socket & world-writable parent dir are refused (fall back to web).
    let unsafe_dir = tmp.path().join("world-writable");
    std::fs::create_dir_all(&unsafe_dir).unwrap();
    std::fs::set_permissions(&unsafe_dir, std::fs::Permissions::from_mode(0o777)).unwrap();
    let unsafe_sock = unsafe_dir.join("mixtape-desktop.sock");
    let _unsafe_listener = tokio::net::UnixListener::bind(&unsafe_sock).unwrap();

    let safe_dir = tmp.path().join("private-dir");
    std::fs::create_dir_all(&safe_dir).unwrap();
    std::fs::set_permissions(&safe_dir, std::fs::Permissions::from_mode(0o700)).unwrap();
    let real_sock = safe_dir.join("real.sock");
    let _real_listener = tokio::net::UnixListener::bind(&real_sock).unwrap();
    let symlink_sock = safe_dir.join("link.sock");
    std::os::unix::fs::symlink(&real_sock, &symlink_sock).unwrap();

    let h_unsafe = spawn_open_hub(DesktopOpenConfig {
        socket_candidates: vec![unsafe_sock, symlink_sock],
        binary_candidates: vec![],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    })
    .await;
    let refused_res = h_unsafe
        .post_json_value("/open-hub", &json!({ "path": "/skills" }))
        .await;
    assert_eq!(refused_res["opened"], "web");

    // 3. prefer_browser_if_cold skips cold Desktop launch so path-critical URLs are never dropped,
    //    while normal cold launch spawns & reaps the binary and returns `url` alongside.
    let fake_bin = safe_dir.join("mixtape-desktop");
    std::fs::write(&fake_bin, "#!/bin/sh\nexit 0\n").unwrap();
    std::fs::set_permissions(&fake_bin, std::fs::Permissions::from_mode(0o755)).unwrap();
    let h_cold = spawn_open_hub(DesktopOpenConfig {
        socket_candidates: vec![],
        binary_candidates: vec![fake_bin],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    })
    .await;

    let cold_browser = h_cold
        .post_json_value(
            "/open-hub",
            &json!({ "path": "/mcp/connect/tok_123", "prefer_browser_if_cold": true }),
        )
        .await;
    assert_eq!(cold_browser["opened"], "web");
    assert_eq!(
        cold_browser["url"],
        "https://hub.example.test/mcp/connect/tok_123"
    );

    #[cfg(not(target_os = "macos"))]
    {
        let cold_launch = h_cold
            .post_json_value("/open-hub", &json!({ "path": "/skills" }))
            .await;
        assert_eq!(cold_launch["opened"], "desktop");
        assert_eq!(cold_launch["method"], "launch");
        assert_eq!(cold_launch["url"], "https://hub.example.test/skills");
    }

    // 4. Unix socket mock in 0700 owner dir -> focuses running Mixtape Desktop,
    //    writes `open <path>\n`, and skips socket for query-string paths.
    let sock_path = safe_dir.join("mixtape-desktop.sock");
    let unix_listener = tokio::net::UnixListener::bind(&sock_path).unwrap();
    let received_task = tokio::spawn(async move {
        let (mut stream, _) = unix_listener.accept().await.unwrap();
        let mut buf = String::new();
        stream.read_to_string(&mut buf).await.unwrap();
        buf
    });

    let h2 = spawn_open_hub(DesktopOpenConfig {
        socket_candidates: vec![sock_path],
        binary_candidates: vec![],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    })
    .await;

    // Query-string path is not sent over the control socket; falls back to web.
    let query_res = h2
        .post_json_value("/open-hub", &json!({ "path": "/skills?outside=1" }))
        .await;
    assert_eq!(query_res["opened"], "web");
    assert_eq!(
        query_res["url"],
        "https://hub.example.test/skills?outside=1"
    );

    let focus_res = h2
        .post_json_value(
            "/open-hub",
            &json!({ "path": "/mcp/connect/tok_123", "prefer_browser_if_cold": true }),
        )
        .await;
    assert_eq!(focus_res["opened"], "desktop");
    assert_eq!(focus_res["method"], "focus");
    assert_eq!(
        focus_res["url"],
        "https://hub.example.test/mcp/connect/tok_123"
    );

    let got_cmd = tokio::time::timeout(Duration::from_secs(2), received_task)
        .await
        .unwrap()
        .unwrap();
    assert_eq!(got_cmd, "open /mcp/connect/tok_123\n");
}

#[tokio::test]
async fn power_up_artifacts_subagents_and_mcp_secret_link() {
    // 1. Enabled hub mock (Artifacts + Subagents + MCP secret link).
    let h = OverlayHarness::spawn_api().await;

    // Artifacts list, read (with comments), promote (valid + validation rejection).
    let arts = h.get_json("/artifacts").await;
    assert_eq!(arts["enabled"], true);
    assert_eq!(arts["count"], 1);
    assert!(arts["hub_url"].as_str().unwrap().ends_with("/artifacts"));

    let art_detail = h.get_json("/artifacts/q3-report").await;
    assert_eq!(art_detail["unresolved_comments"], 1);
    assert_eq!(art_detail["comments"].as_array().unwrap().len(), 1);
    assert!(
        art_detail["hub_url"]
            .as_str()
            .unwrap()
            .ends_with("/artifacts/q3-report")
    );

    assert_eq!(
        h.post_json("/artifacts/q3-report/promote", &json!({ "version": 0 }))
            .await
            .status(),
        StatusCode::BAD_REQUEST
    );

    let ok_promote = h
        .post_json_value("/artifacts/q3-report/promote", &json!({ "version": 2 }))
        .await;
    assert_eq!(ok_promote["artifact"]["live"], 2);

    // Subagents list, read, upsert, delete.
    let subs = h.get_json("/subagents").await;
    assert_eq!(subs["enabled"], true);
    assert_eq!(subs["count"], 1);

    let sub_read = h.get_json("/subagents/code-reviewer").await;
    assert_eq!(sub_read["name"], "code-reviewer");

    assert_eq!(
        h.put_json(
            "/subagents/code-reviewer",
            &json!({ "content": "---\nname: code-reviewer\ndescription: Updated\n---\nBody\n" }),
        )
        .await
        .status(),
        StatusCode::OK
    );

    assert_eq!(
        h.delete_api("/subagents/code-reviewer").await.status(),
        StatusCode::OK
    );

    // MCP secret-link validation + valid key_name / oauth_server bridging.
    for bad in [
        json!({}),
        json!({ "key_name": "a", "oauth_server": "b" }),
        json!({ "key_name": "BAD KEY!" }),
        json!({ "oauth_server": "../escape" }),
    ] {
        assert_eq!(
            h.post_json("/mcp/secret-link", &bad).await.status(),
            StatusCode::BAD_REQUEST,
            "{bad}"
        );
    }

    let link_res = h
        .post_json_value(
            "/mcp/secret-link",
            &json!({ "key_name": "search_api_key", "note": "From overlay" }),
        )
        .await;
    assert_eq!(link_res["link_id"], "tok_123");

    // 2. Disabled hub mock: Artifacts & Subagents cleanly answer `{ enabled: false, ... }`.
    let off_router = Router::new().route(
        "/gateway/mixtape",
        post(|Json(body): Json<Value>| async move {
            let id = body.get("id").cloned().unwrap_or(json!(1));
            let tool = body
                .pointer("/params/name")
                .and_then(Value::as_str)
                .unwrap_or("");
            let msg = if tool == "list_artifacts" {
                "Artifacts is off on this hub; the owner can turn it on in Settings."
            } else {
                "Subagents is off on this hub; the owner can turn it on in Settings."
            };
            Json(json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": { "content": [{ "type": "text", "text": msg }], "isError": true }
            }))
        }),
    );
    let (off_port, _off_handle) = spawn_router(off_router).await;
    let h2 = OverlayHarness::spawn_on_paths(
        h.paths.clone(),
        |port| UpstreamOrigin::fixed("http://127.0.0.1:1", port),
        |s| {
            s.gateway_override = Some((
                format!("http://127.0.0.1:{off_port}"),
                Zeroizing::new("atg_test_gateway_token".to_owned()),
            ));
        },
    )
    .await;

    let arts_off = h2.get_json("/artifacts").await;
    assert_eq!(arts_off["enabled"], false);
    assert_eq!(arts_off["artifacts"], json!([]));

    let subs_off = h2.get_json("/subagents").await;
    assert_eq!(subs_off["enabled"], false);
    assert_eq!(subs_off["subagents"], json!([]));
}

#[test]
fn overlay_js_never_wipes_tab_caches_and_guards_all_list_renderers_for_swr() {
    let js = include_str!("../../assets/t3-overlay/overlay.js");
    let core = include_str!("../../assets/overlay-core.js");

    // 1. No mutation handler may wipe a cached tab list to null (root cause of "No skills yet.").
    for tab in [
        "skills",
        "instructions",
        "memory",
        "hooks",
        "mcp",
        "subagents",
        "artifacts",
    ] {
        let wipe = format!("this.state.items.{tab} = null");
        assert!(
            !js.contains(&wipe),
            "overlay.js must not wipe cached tab list with `{wipe}`; patch in-place + silent SWR instead"
        );
    }

    // 2. Every list renderer must guard against uninitialized null cache with ensureTabLoaded(tab).
    for (renderer, tab) in [
        ("renderSkillsList() {", "skills"),
        ("renderInstructionsList() {", "instructions"),
        ("renderMemoryList() {", "memory"),
        ("renderHooksList() {", "hooks"),
        ("renderMcpList() {", "mcp"),
        ("renderSubagentsList() {", "subagents"),
        ("renderArtifactsList() {", "artifacts"),
    ] {
        let start = js
            .find(renderer)
            .unwrap_or_else(|| panic!("missing {renderer} in overlay.js"));
        let snippet = &js[start..(start + 160).min(js.len())];
        let guard = format!(r#"if (!this.ensureTabLoaded("{tab}")) return;"#);
        assert!(
            snippet.contains(&guard),
            "{renderer} must start with `{guard}` so null cache never renders an empty state"
        );
    }

    // 3. Optimistic per-skill busy isolation, SWR freshness/deduplication, and hover/focus prefetch.
    assert!(
        js.contains("busySkills: new Set()"),
        "overlay.js must track busy skills per-skill via a Set"
    );
    assert!(
        !js.contains("skillBusyKey"),
        "overlay.js must not lock all skills with a single global skillBusyKey"
    );
    assert!(
        core.contains("inFlightTabs = new Map()")
            && js.contains("this.inFlightTabs = this.cache.inFlightTabs"),
        "overlay-core.js and overlay.js must deduplicate in-flight tab loads"
    );
    assert!(
        core.contains("TAB_STALE_MS = 15_000"),
        "overlay-core.js must use 15s SWR freshness window"
    );
    assert!(
        js.contains("onMouseenter: () => this.prefetchTab(t.id)")
            && js.contains("onFocus: () => this.prefetchTab(t.id)"),
        "overlay.js must prefetch uncached tabs on hover and focus"
    );
    assert!(
        js.contains("!this.state.status.hub_reachable"),
        "prefetchTab must skip firing requests when hub is offline/unreachable"
    );
    assert!(
        core.contains("detailVersions = new Map()")
            && js.contains("this.detailVersions = this.cache.detailVersions")
            && !js.contains("inFlightDetails")
            && !core.contains("inFlightDetails"),
        "overlay-core.js and overlay.js must guard detail SWR refreshes with detailVersions and drop dead inFlightDetails"
    );
}

async fn wait_for_session_file(path: &std::path::Path) {
    for _ in 0..50 {
        if path.exists() {
            return;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }
    panic!("expected {} to be written on server start", path.display());
}

async fn assert_headless_api_routes(client: &reqwest::Client, session: &OverlaySession) {
    let bearer = format!("Bearer {}", session.token);

    let status_resp = client
        .get(format!("{}/status", session.base_url))
        .header(header::AUTHORIZATION, &bearer)
        .send()
        .await
        .unwrap();
    assert_eq!(status_resp.status(), StatusCode::OK);
    let status_json: Value = status_resp.json().await.unwrap();
    assert_eq!(status_json["hub_reachable"], true);
    assert_eq!(status_json["state"], "synced");

    for (method, path, body) in [
        (reqwest::Method::GET, "/skills", None),
        (reqwest::Method::GET, "/skills/private/deploy", None),
        (
            reqwest::Method::PUT,
            "/skills/private/herdr-test",
            Some(json!({ "content": "# Herdr skill\nWorks headlessly.\n" })),
        ),
        (
            reqwest::Method::POST,
            "/skills/private/deploy/agents",
            Some(json!({ "on": true })),
        ),
        (
            reqwest::Method::POST,
            "/skills/private/deploy/placement",
            Some(json!({ "only_projects": ["mixtape"] })),
        ),
        (reqwest::Method::DELETE, "/skills/private/herdr-test", None),
        (reqwest::Method::GET, "/instructions", None),
        (
            reqwest::Method::PUT,
            "/instructions/global/AGENTS.md",
            Some(json!({ "content": "# Global rules\n" })),
        ),
        (reqwest::Method::GET, "/memory", None),
        (
            reqwest::Method::PUT,
            "/memory/herdr-note",
            Some(json!({ "content": "# Note\n" })),
        ),
        (reqwest::Method::GET, "/hooks", None),
        (reqwest::Method::GET, "/mcp", None),
        (reqwest::Method::GET, "/review", None),
        (reqwest::Method::GET, "/subagents", None),
        (
            reqwest::Method::PUT,
            "/subagents/reviewer",
            Some(json!({ "content": "---\nname: reviewer\ndescription: Review\n---\nReview." })),
        ),
        (reqwest::Method::DELETE, "/subagents/reviewer", None),
    ] {
        let mut req = client
            .request(method.clone(), format!("{}{path}", session.base_url))
            .header(header::AUTHORIZATION, &bearer);
        if let Some(b) = body {
            req = req.json(&b);
        }
        let resp = req.send().await.unwrap();
        assert_eq!(
            resp.status(),
            StatusCode::OK,
            "headless loopback {method} {path} failed"
        );
    }
}

async fn assert_headless_security_gates(client: &reqwest::Client, session: &OverlaySession) {
    let bearer = format!("Bearer {}", session.token);
    for (label, req, expected) in [
        (
            "missing auth",
            client.get(format!("{}/status", session.base_url)),
            StatusCode::UNAUTHORIZED,
        ),
        (
            "wrong token",
            client
                .get(format!("{}/status", session.base_url))
                .header(header::AUTHORIZATION, "Bearer wrong-token"),
            StatusCode::UNAUTHORIZED,
        ),
        (
            "bad host",
            client
                .get(format!("{}/status", session.base_url))
                .header(header::HOST, format!("evil.example:{}", session.port))
                .header(header::AUTHORIZATION, &bearer),
            StatusCode::FORBIDDEN,
        ),
        (
            "evil origin",
            client
                .get(format!("{}/status", session.base_url))
                .header(header::ORIGIN, "https://evil.example")
                .header(header::AUTHORIZATION, &bearer),
            StatusCode::FORBIDDEN,
        ),
        (
            "cross-site sec-fetch",
            client
                .get(format!("{}/status", session.base_url))
                .header("sec-fetch-site", "cross-site")
                .header(header::AUTHORIZATION, &bearer),
            StatusCode::FORBIDDEN,
        ),
    ] {
        assert_eq!(req.send().await.unwrap().status(), expected, "{label}");
    }
}

#[tokio::test]
async fn overlay_session_file_and_headless_loopback_api_work_without_t3_server_runtime() {
    let (gw_port, gw_log, gw_handle) = spawn_mock_gateway().await;
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());

    // Confirm T3 Code is completely absent (no ~/.t3/userdata/server-runtime.json).
    assert!(!tmp.path().join(".t3/userdata/server-runtime.json").exists());

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let port = listener.local_addr().unwrap().port();
    let mut state = OverlayState::new(paths.clone(), port).unwrap();
    state.disable_local_sync = true;
    state.startup_retry_budget = Duration::ZERO;
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    let state = Arc::new(state);
    let expected_token = state.identity.api_token().to_owned();

    let (shutdown_tx, shutdown_rx) = tokio::sync::oneshot::channel::<()>();
    let server_handle = tokio::spawn({
        let state = Arc::clone(&state);
        async move {
            serve_with_session(listener, state, async move {
                let _ = shutdown_rx.await;
            })
            .await
        }
    });

    let sess_file = session_path(&paths);
    wait_for_session_file(&sess_file).await;

    let run_mode = std::fs::symlink_metadata(sess_file.parent().unwrap())
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(run_mode, 0o700);
    let file_mode = std::fs::symlink_metadata(&sess_file)
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(file_mode, 0o600);

    let session: OverlaySession =
        serde_json::from_str(&std::fs::read_to_string(&sess_file).unwrap()).unwrap();
    assert_eq!(session.version, 1);
    assert_eq!(session.port, port);
    assert_eq!(
        session.base_url,
        format!("http://127.0.0.1:{port}/__mixtape__/api")
    );
    assert_eq!(session.token, expected_token);
    assert_eq!(session.pid, std::process::id());

    let client = no_redirect_client();
    assert_headless_api_routes(&client, &session).await;
    assert_headless_security_gates(&client, &session).await;
    assert!(!gw_log.calls.lock().unwrap().is_empty());

    // Graceful shutdown removes overlay-session.json cleanly.
    let _ = shutdown_tx.send(());
    server_handle.await.unwrap().unwrap();
    assert!(
        !sess_file.exists(),
        "overlay-session.json must be removed on graceful shutdown"
    );

    gw_handle.abort();
}

#[tokio::test]
async fn serve_with_session_refuses_symlinks_and_preserves_replacement_on_shutdown() {
    // 1. Symlinked run/ directory causes serve_with_session to refuse startup cleanly.
    let bad_tmp = tempfile::tempdir().unwrap();
    let bad_paths = Paths::new(bad_tmp.path());
    let outside = bad_tmp.path().join("outside");
    std::fs::create_dir_all(&outside).unwrap();
    let bad_state_dir = bad_paths.state.parent().unwrap();
    std::fs::create_dir_all(bad_state_dir).unwrap();
    std::os::unix::fs::symlink(&outside, bad_state_dir.join("run")).unwrap();

    let bad_listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let bad_port = bad_listener.local_addr().unwrap().port();
    let bad_state = Arc::new(OverlayState::new(bad_paths, bad_port).unwrap());
    let err = serve_with_session(bad_listener, bad_state, async {})
        .await
        .unwrap_err();
    assert!(err.contains("symlink"), "{err}");
    assert!(!outside.join("overlay-session.json").exists());

    // 2. Stopping an older server never clobbers a restarting replacement's overlay-session.json.
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let l1 = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let p1 = l1.local_addr().unwrap().port();
    let s1 = Arc::new(OverlayState::new(paths.clone(), p1).unwrap());
    let (tx1, rx1) = tokio::sync::oneshot::channel::<()>();
    let h1 = tokio::spawn(serve_with_session(l1, s1, async move {
        let _ = rx1.await;
    }));
    let sess_file = session_path(&paths);
    wait_for_session_file(&sess_file).await;

    let l2 = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let p2 = l2.local_addr().unwrap().port();
    let s2 = Arc::new(OverlayState::new(paths.clone(), p2).unwrap());
    let tok2 = s2.identity.api_token().to_owned();
    let (tx2, rx2) = tokio::sync::oneshot::channel::<()>();
    let h2 = tokio::spawn(serve_with_session(l2, s2, async move {
        let _ = rx2.await;
    }));
    for _ in 0..50 {
        if let Ok(raw) = std::fs::read_to_string(&sess_file)
            && raw.contains(&tok2)
        {
            break;
        }
        tokio::time::sleep(Duration::from_millis(10)).await;
    }

    let _ = tx1.send(());
    h1.await.unwrap().unwrap();
    let after_old_exit: OverlaySession =
        serde_json::from_str(&std::fs::read_to_string(&sess_file).unwrap()).unwrap();
    assert_eq!(after_old_exit.port, p2);
    assert_eq!(after_old_exit.token, tok2);

    let _ = tx2.send(());
    h2.await.unwrap().unwrap();
    assert!(!sess_file.exists());
}
