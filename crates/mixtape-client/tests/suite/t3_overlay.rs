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
    DESKTOP_FRONTEND_WATCH_PATH, OVERLAY_FONT_PATH, OVERLAY_SCRIPT_PATH,
};
use mixtape_client::t3_overlay::{DesktopOpenConfig, OverlayState, UpstreamOrigin, app};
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

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let runtime_file = tmp.path().join(".t3/userdata/server-runtime.json");
    std::fs::create_dir_all(runtime_file.parent().unwrap()).unwrap();
    std::fs::write(
        &runtime_file,
        format!(r#"{{"origin":"http://127.0.0.1:{upstream_port}"}}"#),
    )
    .unwrap();

    // 2. Bind overlay server on loopback.
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let expected_pk = identity.public_key_b64url().to_owned();
    let expected_fp = identity.fingerprint().to_owned();
    let expected_instance = identity.instance().to_owned();

    let mut state = OverlayState::with_parts(
        paths.clone(),
        identity,
        UpstreamOrigin::from_runtime_path(runtime_file.clone(), overlay_port),
        overlay_port,
    )
    .unwrap();
    state.heartbeat = Duration::from_millis(60);
    state.disable_local_sync = true;
    state.startup_retry_budget = Duration::ZERO;
    let state = Arc::new(state);
    let overlay_router = app(Arc::clone(&state));
    let _overlay_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    // 3. Keypair persistence & 0600 permissions check.
    let mode = std::fs::metadata(&paths.t3_overlay_key)
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(mode, 0o600);
    let reloaded = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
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
    let client = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();
    let html_challenge = "fedcba9876543210fedcba9876543210";
    let resp = client
        .get(format!("http://127.0.0.1:{overlay_port}/"))
        .header(DESKTOP_FRONTEND_HEADER, html_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let resp_inst = resp
        .headers()
        .get(DESKTOP_FRONTEND_HEADER)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
    let resp_ct = resp
        .headers()
        .get(header::CONTENT_TYPE)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
    let resp_sig = resp
        .headers()
        .get(DESKTOP_FRONTEND_PROOF)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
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
    let js_resp = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_SCRIPT_PATH}"
        ))
        .header(DESKTOP_FRONTEND_HEADER, js_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(js_resp.status(), StatusCode::OK);
    let js_ct = js_resp
        .headers()
        .get(header::CONTENT_TYPE)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
    let js_sig = js_resp
        .headers()
        .get(DESKTOP_FRONTEND_PROOF)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
    let js_bytes = js_resp.bytes().await.unwrap();
    let js_text = std::str::from_utf8(&js_bytes).unwrap();
    assert!(js_text.contains(state.identity.api_token()));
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
    assert!(js_text.contains(OVERLAY_FONT_PATH));
    assert!(js_text.contains("new FontFace("));
    assert!(js_text.contains("mx-reel-spin"));
    assert!(js_text.contains("mixtape-t3-pill-icon"));
    assert!(js_text.contains("Overlay settings"));
    assert!(js_text.contains("/open-hub"));
    assert!(js_text.contains("/review/bring-in"));
    assert!(js_text.contains("/skills/import-github"));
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

    // 7b. Signed /__mixtape__/fonts/alfa-slab-one.woff2 serves font/woff2 with ML-DSA-44 proof
    //     and blocks requests lacking challenge + same-origin.
    let font_challenge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb";
    let font_resp = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_FONT_PATH}"
        ))
        .header(DESKTOP_FRONTEND_HEADER, font_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(font_resp.status(), StatusCode::OK);
    let font_ct = font_resp
        .headers()
        .get(header::CONTENT_TYPE)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
    assert_eq!(font_ct, "font/woff2");
    assert_eq!(
        font_resp
            .headers()
            .get(header::X_CONTENT_TYPE_OPTIONS)
            .unwrap()
            .to_str()
            .unwrap(),
        "nosniff"
    );
    assert_eq!(
        font_resp
            .headers()
            .get("cross-origin-resource-policy")
            .unwrap()
            .to_str()
            .unwrap(),
        "same-origin"
    );
    let font_sig = font_resp
        .headers()
        .get(DESKTOP_FRONTEND_PROOF)
        .unwrap()
        .to_str()
        .unwrap()
        .to_owned();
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

    let font_same_origin = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_FONT_PATH}"
        ))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(font_same_origin.status(), StatusCode::OK);
    assert_eq!(
        font_same_origin
            .headers()
            .get(header::CONTENT_TYPE)
            .unwrap()
            .to_str()
            .unwrap(),
        "font/woff2"
    );
    assert!(font_same_origin.bytes().await.unwrap().starts_with(b"wOF2"));

    let font_bare = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_FONT_PATH}"
        ))
        .send()
        .await
        .unwrap();
    assert_eq!(font_bare.status(), StatusCode::FORBIDDEN);

    let font_cross_site = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_FONT_PATH}"
        ))
        .header("sec-fetch-site", "cross-site")
        .send()
        .await
        .unwrap();
    assert_eq!(font_cross_site.status(), StatusCode::FORBIDDEN);

    let font_bad_host = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_FONT_PATH}"
        ))
        .header(header::HOST, "evil.example:47391")
        .header(DESKTOP_FRONTEND_HEADER, font_challenge)
        .send()
        .await
        .unwrap();
    assert_eq!(font_bad_host.status(), StatusCode::FORBIDDEN);

    // 8. Static assets pass through signed without HTML injection.
    let asset = client
        .get(format!("http://127.0.0.1:{overlay_port}/assets/app.js"))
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
    ] {
        let r = client
            .request(method, format!("http://127.0.0.1:{overlay_port}{path}"))
            .send()
            .await
            .unwrap();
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
        let r = client
            .get(format!("http://127.0.0.1:{overlay_port}{dev_path}"))
            .send()
            .await
            .unwrap();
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
    let _ = state.upstream.reload();
    let v2_html = client
        .get(format!("http://127.0.0.1:{overlay_port}/"))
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
    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, _gw_handle) = spawn_router(gw_router).await;

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.disable_local_sync = true;
    state.startup_retry_budget = Duration::ZERO;
    let state = Arc::new(state);
    let overlay_router = app(state);
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

    // 1. Production Electron `stripDesktopOriginHeaders` path:
    //    `Origin` and `Sec-Fetch-*` stripped on validated loopback `Host`.
    // 1a. Stripped-origin OPTIONS preflight with Access-Control-Request-Method -> 204 + ACAO: t3code://app.
    let stripped_preflight = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .header(header::ACCESS_CONTROL_REQUEST_HEADERS, "authorization")
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_preflight.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        stripped_preflight
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_ORIGIN
    );
    assert_eq!(
        stripped_preflight
            .headers()
            .get(header::ACCESS_CONTROL_MAX_AGE)
            .unwrap()
            .to_str()
            .unwrap(),
        "600"
    );
    assert_eq!(
        stripped_preflight
            .headers()
            .get(header::VARY)
            .unwrap()
            .to_str()
            .unwrap(),
        "Origin, Access-Control-Request-Private-Network"
    );

    // 1b. Stripped-origin OPTIONS with PNA header echoes Access-Control-Allow-Private-Network: true.
    let stripped_pna = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .header("access-control-request-private-network", "true")
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_pna.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        stripped_pna
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_ORIGIN
    );
    assert_eq!(
        stripped_pna
            .headers()
            .get("access-control-allow-private-network")
            .unwrap()
            .to_str()
            .unwrap(),
        "true"
    );

    // 1c. Stripped-origin OPTIONS WITHOUT Access-Control-Request-Method -> 403, no CORS headers.
    let bare_options = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .send()
        .await
        .unwrap();
    assert_eq!(bare_options.status(), StatusCode::FORBIDDEN);
    assert!(
        bare_options
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    // 1d. Stripped-origin GET WITH valid Bearer -> 200 + ACAO: t3code://app.
    let stripped_get_ok = client
        .get(api_url("/status"))
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(stripped_get_ok.status(), StatusCode::OK);
    assert_eq!(
        stripped_get_ok
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_ORIGIN
    );

    // 1e. Stripped-origin GET WITHOUT Bearer -> 401 + ACAO: t3code://app.
    let stripped_get_no_auth = client.get(api_url("/status")).send().await.unwrap();
    assert_eq!(stripped_get_no_auth.status(), StatusCode::UNAUTHORIZED);
    assert_eq!(
        stripped_get_no_auth
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_ORIGIN
    );

    // 2. Wrong Origin -> 403, no CORS header (both GET and OPTIONS).
    let bad_origin = client
        .get(api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_origin.status(), StatusCode::FORBIDDEN);
    assert!(
        bad_origin
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    let bad_origin_options = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_origin_options.status(), StatusCode::FORBIDDEN);
    assert!(
        bad_origin_options
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    // 3. Wrong Host -> 403.
    let bad_host = client
        .get(api_url("/status"))
        .header(header::HOST, "evil.example:47391")
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host.status(), StatusCode::FORBIDDEN);

    // 4. Missing or wrong Bearer token -> 401.
    let no_token = client
        .get(api_url("/status"))
        .header(header::ORIGIN, "t3code://app")
        .send()
        .await
        .unwrap();
    assert_eq!(no_token.status(), StatusCode::UNAUTHORIZED);

    let wrong_token = client
        .get(api_url("/status"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, "Bearer wrong-token")
        .send()
        .await
        .unwrap();
    assert_eq!(wrong_token.status(), StatusCode::UNAUTHORIZED);

    // 5. OPTIONS preflight returns exact validated Origin (never `*`), Vary, and PNA when requested.
    let preflight = client
        .request(reqwest::Method::OPTIONS, api_url("/skills"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .send()
        .await
        .unwrap();
    assert_eq!(preflight.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        preflight
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_ORIGIN
    );
    assert!(
        preflight
            .headers()
            .get("access-control-allow-private-network")
            .is_none()
    );
    assert_eq!(
        preflight
            .headers()
            .get(header::VARY)
            .unwrap()
            .to_str()
            .unwrap(),
        "Origin, Access-Control-Request-Private-Network"
    );
    let allowed_hdrs = preflight
        .headers()
        .get(header::ACCESS_CONTROL_ALLOW_HEADERS)
        .unwrap()
        .to_str()
        .unwrap();
    assert!(allowed_hdrs.contains("Authorization"));
    assert!(allowed_hdrs.contains("Content-Type"));

    // 5b. Chromium/Electron Private Network Access preflight on t3code://app and t3code-dev://app.
    for allowed in [T3_DESKTOP_ORIGIN, T3_DESKTOP_DEV_ORIGIN] {
        let pna = client
            .request(reqwest::Method::OPTIONS, api_url("/status"))
            .header(header::ORIGIN, allowed)
            .header("access-control-request-private-network", "true")
            .send()
            .await
            .unwrap();
        assert_eq!(pna.status(), StatusCode::NO_CONTENT, "{allowed}");
        assert_eq!(
            pna.headers()
                .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
                .unwrap()
                .to_str()
                .unwrap(),
            allowed
        );
        assert_eq!(
            pna.headers()
                .get("access-control-allow-private-network")
                .unwrap()
                .to_str()
                .unwrap(),
            "true"
        );
        assert_eq!(
            pna.headers().get(header::VARY).unwrap().to_str().unwrap(),
            "Origin, Access-Control-Request-Private-Network"
        );
    }

    // 5c. Disallowed Origin with PNA header is still strictly rejected (403) with no CORS/PNA headers.
    let evil_pna = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .header(header::ORIGIN, "https://evil.example")
        .header("access-control-request-private-network", "true")
        .send()
        .await
        .unwrap();
    assert_eq!(evil_pna.status(), StatusCode::FORBIDDEN);
    assert!(
        evil_pna
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );
    assert!(
        evil_pna
            .headers()
            .get("access-control-allow-private-network")
            .is_none()
    );

    // 5d. t3code-dev://app is accepted for authenticated API calls.
    let dev_status = client
        .get(api_url("/status"))
        .header(header::ORIGIN, T3_DESKTOP_DEV_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(dev_status.status(), StatusCode::OK);
    assert_eq!(
        dev_status
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .unwrap()
            .to_str()
            .unwrap(),
        T3_DESKTOP_DEV_ORIGIN
    );

    // 5e. Same-origin non-OPTIONS requests without Origin succeed when Sec-Fetch-Site: same-origin
    //     and Bearer token both pass (with no ACAO header), and still require Bearer auth.
    let same_origin_ok = client
        .get(api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_ok.status(), StatusCode::OK);
    assert!(
        same_origin_ok
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    let same_origin_no_token = client
        .get(api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_no_token.status(), StatusCode::UNAUTHORIZED);

    for sfs in ["cross-site", "same-site", "none"] {
        let disallowed_sfs = client
            .get(api_url("/status"))
            .header("sec-fetch-site", sfs)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .send()
            .await
            .unwrap();
        assert_eq!(disallowed_sfs.status(), StatusCode::FORBIDDEN, "{sfs}");
        assert!(
            disallowed_sfs
                .headers()
                .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
                .is_none()
        );
    }

    let options_no_origin = client
        .request(reqwest::Method::OPTIONS, api_url("/status"))
        .header("sec-fetch-site", "same-origin")
        .header(header::ACCESS_CONTROL_REQUEST_METHOD, "GET")
        .send()
        .await
        .unwrap();
    assert_eq!(options_no_origin.status(), StatusCode::FORBIDDEN);
    assert!(
        options_no_origin
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    // 6. Valid Origin: t3code://app + Bearer token -> full CRUD & read-only checks.
    let status: Value = client
        .get(api_url("/status"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(status["state"], "synced");
    assert_eq!(status["release"], 12);
    assert_eq!(status["review_count"], 0);

    // Skills list, read, upsert (valid + secret refusal), delete.
    let skills: Value = client
        .get(api_url("/skills"))
        .header(header::ORIGIN, format!("http://127.0.0.1:{overlay_port}"))
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(skills["count"], 1);

    let skill: Value = client
        .get(api_url("/skills/private/deploy"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(skill["name"], "deploy");

    let upsert_ok = client
        .put(api_url("/skills/private/deploy"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "# Updated skill\n" }))
        .send()
        .await
        .unwrap();
    assert_eq!(upsert_ok.status(), StatusCode::OK);

    // Secret refusal surfaces cleanly as 422.
    let upsert_secret = client
        .put(api_url("/skills/private/deploy"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "key = sk-secret-token" }))
        .send()
        .await
        .unwrap();
    assert_eq!(upsert_secret.status(), StatusCode::UNPROCESSABLE_ENTITY);

    let del_ok = client
        .delete(api_url("/skills/private/deploy"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(del_ok.status(), StatusCode::OK);

    // Memory list, read, upsert.
    let mem: Value = client
        .get(api_url("/memory"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(mem["count"], 1);
    let mem_put = client
        .put(api_url("/memory/memory/notes.md"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "# Updated note\n" }))
        .send()
        .await
        .unwrap();
    assert_eq!(mem_put.status(), StatusCode::OK);

    // Instructions list, read, upsert.
    let inst_put = client
        .put(api_url("/instructions/global/AGENTS.md"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "# Updated rules\n" }))
        .send()
        .await
        .unwrap();
    assert_eq!(inst_put.status(), StatusCode::OK);

    // Hooks & MCP are read-only and include Hub deep-links.
    let hooks: Value = client
        .get(api_url("/hooks"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(hooks["count"], 1);
    assert!(hooks["hub_url"].as_str().unwrap().ends_with("/hooks"));

    let hooks_put = client
        .put(api_url("/hooks/global/guard"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "nope" }))
        .send()
        .await
        .unwrap();
    assert_eq!(hooks_put.status(), StatusCode::METHOD_NOT_ALLOWED);

    let mcp: Value = client
        .get(api_url("/mcp"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert!(mcp["hub_url"].as_str().unwrap().ends_with("/mcp"));

    // Sync trigger endpoint works cleanly.
    let sync_res: Value = client
        .post(api_url("/sync"))
        .header(header::ORIGIN, "t3code://app")
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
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

    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, _gw_handle) = spawn_router(gw_router).await;

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed(&format!("http://127.0.0.1:{upstream_port}"), overlay_port),
        overlay_port,
    )
    .unwrap();
    state.max_bytes = 2048;
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.disable_local_sync = true;
    state.startup_retry_budget = Duration::ZERO;
    let state = Arc::new(state);
    let overlay_router = app(Arc::clone(&state));
    let _overlay_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();

    // 1. overlay.js rejects bad Host and cross-origin/missing-header requests without leaking token.
    let bad_host_js = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_SCRIPT_PATH}"
        ))
        .header(header::HOST, "evil.example:47391")
        .header(DESKTOP_FRONTEND_HEADER, "0123456789abcdef0123456789abcdef")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host_js.status(), StatusCode::FORBIDDEN);
    assert!(!bad_host_js.text().await.unwrap().contains(&token));

    let cross_site_js = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_SCRIPT_PATH}"
        ))
        .header("sec-fetch-site", "cross-site")
        .send()
        .await
        .unwrap();
    assert_eq!(cross_site_js.status(), StatusCode::FORBIDDEN);
    assert_eq!(
        cross_site_js
            .headers()
            .get("cross-origin-resource-policy")
            .unwrap()
            .to_str()
            .unwrap(),
        "same-origin"
    );
    assert_eq!(
        cross_site_js
            .headers()
            .get(header::X_CONTENT_TYPE_OPTIONS)
            .unwrap()
            .to_str()
            .unwrap(),
        "nosniff"
    );
    assert!(!cross_site_js.text().await.unwrap().contains(&token));

    let bare_js = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_SCRIPT_PATH}"
        ))
        .send()
        .await
        .unwrap();
    assert_eq!(bare_js.status(), StatusCode::FORBIDDEN);
    assert!(!bare_js.text().await.unwrap().contains(&token));

    // Same-origin fetch succeeds with CORP + nosniff.
    let same_origin_js = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{OVERLAY_SCRIPT_PATH}"
        ))
        .header("sec-fetch-site", "same-origin")
        .send()
        .await
        .unwrap();
    assert_eq!(same_origin_js.status(), StatusCode::OK);
    assert_eq!(
        same_origin_js
            .headers()
            .get("cross-origin-resource-policy")
            .unwrap()
            .to_str()
            .unwrap(),
        "same-origin"
    );
    assert_eq!(
        same_origin_js
            .headers()
            .get(header::X_CONTENT_TYPE_OPTIONS)
            .unwrap()
            .to_str()
            .unwrap(),
        "nosniff"
    );
    assert!(same_origin_js.text().await.unwrap().contains(&token));

    // Bad Host is also rejected on / and /@t3code/desktop-frontend.
    let bad_host_root = client
        .get(format!("http://127.0.0.1:{overlay_port}/threads/123"))
        .header(header::HOST, "evil.example:47391")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host_root.status(), StatusCode::FORBIDDEN);

    let bad_host_watch = client
        .get(format!(
            "http://127.0.0.1:{overlay_port}{DESKTOP_FRONTEND_WATCH_PATH}"
        ))
        .header(header::HOST, "evil.example:47391")
        .header(DESKTOP_FRONTEND_HEADER, "0123456789abcdef0123456789abcdef")
        .send()
        .await
        .unwrap();
    assert_eq!(bad_host_watch.status(), StatusCode::FORBIDDEN);

    // 2. Path-normalization bypass attempts (sent raw over TCP so reqwest doesn't pre-normalize).
    for raw_target in [
        "/x/../api/threads",
        "//api/threads",
        "/%61pi/threads",
        "/%2e%2e/api/threads",
        "/foo\\bar",
    ] {
        let mut s = tokio::net::TcpStream::connect(("127.0.0.1", overlay_port))
            .await
            .unwrap();
        let req = format!(
            "GET {raw_target} HTTP/1.1\r\nHost: 127.0.0.1:{overlay_port}\r\nConnection: close\r\n\r\n"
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
        let r = client
            .get(format!("http://127.0.0.1:{overlay_port}{path}"))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_GATEWAY, "{path}");
    }

    // 4. Non-identity Content-Encoding from upstream fails closed with 502.
    let gz = client
        .get(format!("http://127.0.0.1:{overlay_port}/gzipped"))
        .send()
        .await
        .unwrap();
    assert_eq!(gz.status(), StatusCode::BAD_GATEWAY);

    // 5. Deep SPA HTML route receives injected overlay script; fragment without </body> is untouched.
    let spa = client
        .get(format!("http://127.0.0.1:{overlay_port}/threads/123"))
        .send()
        .await
        .unwrap();
    assert_eq!(spa.status(), StatusCode::OK);
    let spa_html = spa.text().await.unwrap();
    assert!(spa_html.contains("Thread 123"));
    assert!(spa_html.contains(OVERLAY_SCRIPT_PATH));

    let frag = client
        .get(format!("http://127.0.0.1:{overlay_port}/fragment"))
        .send()
        .await
        .unwrap();
    assert_eq!(frag.status(), StatusCode::OK);
    assert!(!frag.text().await.unwrap().contains(OVERLAY_SCRIPT_PATH));

    // 6. Local API path-parameter validation rejects traversal/control/backslash with 400 before gateway.
    for bad_api in [
        "/__mixtape__/api/skills/private/deploy?file=../secret",
        "/__mixtape__/api/skills/private/bad%5Cname",
        "/__mixtape__/api/memory/notes%2F..%2Fsecret",
        "/__mixtape__/api/instructions/global/AGENTS%5Cmd",
    ] {
        let r = client
            .get(format!("http://127.0.0.1:{overlay_port}{bad_api}"))
            .header(header::ORIGIN, "t3code://app")
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_REQUEST, "{bad_api}");
    }
    assert!(
        gw_log.calls.lock().unwrap().is_empty(),
        "invalid API params must be rejected locally before hitting gateway"
    );
}

#[tokio::test]
async fn proxy_startup_retry_waits_for_delayed_upstream() {
    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();

    // 1. Temporarily closed port that binds ~150ms later succeeds with 200 OK instead of 502.
    let probe = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let delayed_port = probe.local_addr().unwrap().port();
    drop(probe);

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let runtime_file = tmp.path().join(".t3/userdata/server-runtime.json");
    std::fs::create_dir_all(runtime_file.parent().unwrap()).unwrap();
    std::fs::write(
        &runtime_file,
        format!(r#"{{"origin":"http://127.0.0.1:{delayed_port}"}}"#),
    )
    .unwrap();

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::from_runtime_path(runtime_file, overlay_port),
        overlay_port,
    )
    .unwrap();
    state.startup_retry_budget = Duration::from_secs(2);
    state.disable_local_sync = true;
    let overlay_router = app(Arc::new(state));
    let _overlay_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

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

    let resp = client
        .get(format!("http://127.0.0.1:{overlay_port}/"))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body = resp.text().await.unwrap();
    assert!(body.contains("DELAYED-T3-READY"), "{body}");
    assert!(body.contains(OVERLAY_SCRIPT_PATH), "{body}");
    delayed_task.abort();
}

#[tokio::test]
async fn proxy_startup_retry_handles_late_runtime_json_and_zero_budget() {
    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();

    // 1. Missing server-runtime.json that appears ~150ms later succeeds with 200 OK.
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let runtime_file = tmp.path().join(".t3/userdata/server-runtime.json");
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::from_runtime_path(runtime_file.clone(), overlay_port),
        overlay_port,
    )
    .unwrap();
    state.startup_retry_budget = Duration::from_secs(2);
    state.disable_local_sync = true;
    let overlay_router = app(Arc::new(state));
    let _overlay_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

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

    let resp = client
        .get(format!("http://127.0.0.1:{overlay_port}/"))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    assert!(resp.text().await.unwrap().contains("LATE-RUNTIME-JSON"));
    delayed_file_task.abort();

    // 2. Zero retry budget returns 502 immediately on dead upstream.
    let tmp2 = tempfile::tempdir().unwrap();
    let paths2 = Paths::new(tmp2.path());
    let listener2 = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port2 = listener2.local_addr().unwrap().port();
    let identity2 = OverlayIdentity::load_or_create(&paths2.t3_overlay_key).unwrap();
    let mut state2 = OverlayState::with_parts(
        paths2,
        identity2,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port2),
        overlay_port2,
    )
    .unwrap();
    state2.startup_retry_budget = Duration::ZERO;
    state2.disable_local_sync = true;
    let overlay_router2 = app(Arc::new(state2));
    let _overlay_handle2 = tokio::spawn(async move {
        let _ = axum::serve(listener2, overlay_router2).await;
    });

    let dead = client
        .get(format!("http://127.0.0.1:{overlay_port2}/"))
        .send()
        .await
        .unwrap();
    assert_eq!(dead.status(), StatusCode::BAD_GATEWAY);
}

#[tokio::test]
async fn proxy_startup_retry_aborts_promptly_on_shutdown() {
    let client = reqwest::Client::builder()
        .no_proxy()
        .redirect(reqwest::redirect::Policy::none())
        .build()
        .unwrap();
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.startup_retry_budget = Duration::from_secs(10);
    state.disable_local_sync = true;
    let state = Arc::new(state);
    let shutdown_tx = state.shutdown_tx.clone();
    let overlay_router = app(state);
    let _overlay_handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let started = tokio::time::Instant::now();
    tokio::spawn(async move {
        tokio::time::sleep(Duration::from_millis(60)).await;
        let _ = shutdown_tx.send(());
    });
    let resp = client
        .get(format!("http://127.0.0.1:{overlay_port}/"))
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
    assert!(
        started.elapsed() < Duration::from_secs(2),
        "shutdown should interrupt startup retry promptly, took {:?}",
        started.elapsed()
    );
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn power_up_skills_github_import_agents_and_placement_validation_and_bridging() {
    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, _gw_handle) = spawn_router(gw_router).await;

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.disable_local_sync = true;
    let overlay_router = app(Arc::new(state));
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

    // 1. GitHub import rejects non-GitHub URLs, traversal, and unknown fields before hitting gateway.
    for bad in [
        json!({ "repo": "https://evil.example/a/b" }),
        json!({ "repo": "../escape/repo" }),
        json!({ "repo": "owner/repo", "git_ref": "main..evil" }),
        json!({ "repo": "owner/repo", "names": ["../bad"] }),
        json!({ "repo": "owner/repo", "extra": "nope" }),
    ] {
        let r = client
            .post(api_url("/skills/import-github"))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .json(&bad)
            .send()
            .await
            .unwrap();
        assert!(
            matches!(
                r.status(),
                StatusCode::BAD_REQUEST | StatusCode::UNPROCESSABLE_ENTITY
            ),
            "expected 400/422 for {bad}, got {}",
            r.status()
        );
    }
    assert!(gw_log.calls.lock().unwrap().is_empty());

    // Valid GitHub import bridges cleanly to add_skill_from_github.
    let gh_ok = client
        .post(api_url("/skills/import-github"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({
            "repo": "owner/skills-repo",
            "git_ref": "main",
            "target": "private",
            "names": ["alpha", "beta"]
        }))
        .send()
        .await
        .unwrap();
    assert_eq!(gh_ok.status(), StatusCode::OK);
    let gh_json: Value = gh_ok.json().await.unwrap();
    assert_eq!(gh_json["ok"], true);
    assert_eq!(gh_json["repo"], "owner/skills-repo");

    // 2. /skills/{scope}/{name}/agents rejects unknown/host agents and bridges valid toggles.
    let bad_agent = client
        .post(api_url("/skills/private/deploy/agents"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "on": false, "agent": "t3" }))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_agent.status(), StatusCode::BAD_REQUEST);

    let toggle_all = client
        .post(api_url("/skills/private/deploy/agents"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "on": false }))
        .send()
        .await
        .unwrap();
    assert_eq!(toggle_all.status(), StatusCode::OK);
    let toggle_all_json: Value = toggle_all.json().await.unwrap();
    assert_eq!(toggle_all_json["on"], false);
    assert!(toggle_all_json["agent"].is_null());

    let toggle_one = client
        .post(api_url("/skills/private/deploy/agents"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "on": true, "agent": "codex" }))
        .send()
        .await
        .unwrap();
    assert_eq!(toggle_one.status(), StatusCode::OK);
    let toggle_one_json: Value = toggle_one.json().await.unwrap();
    assert_eq!(toggle_one_json["agent"], "codex");

    // 3. /skills/{scope}/{name}/placement validates inputs and handles both set and null clear.
    let empty_place = client
        .post(api_url("/skills/private/deploy/placement"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({}))
        .send()
        .await
        .unwrap();
    assert_eq!(empty_place.status(), StatusCode::BAD_REQUEST);

    let bad_proj = client
        .post(api_url("/skills/private/deploy/placement"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "only_projects": ["../escape"] }))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_proj.status(), StatusCode::BAD_REQUEST);

    let set_projects = client
        .post(api_url("/skills/private/deploy/placement"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "only_projects": ["mixtape", "docs"] }))
        .send()
        .await
        .unwrap();
    assert_eq!(set_projects.status(), StatusCode::OK);
    let set_projects_json: Value = set_projects.json().await.unwrap();
    assert_eq!(
        set_projects_json["only_projects"],
        json!(["mixtape", "docs"])
    );

    let clear_projects = client
        .post(api_url("/skills/private/deploy/placement"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "only_projects": null }))
        .send()
        .await
        .unwrap();
    assert_eq!(clear_projects.status(), StatusCode::OK);
    let calls = gw_log.calls.lock().unwrap();
    let last_call = calls.last().unwrap();
    assert_eq!(last_call.0, "set_skill_placement");
    assert_eq!(last_call.1.get("only_projects"), Some(&Value::Null));
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn power_up_review_merges_hub_items_and_local_problems_and_brings_in() {
    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, _gw_handle) = spawn_router(gw_router).await;

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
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

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths,
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.disable_local_sync = true;
    let overlay_router = app(Arc::new(state));
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

    // /status reports honest review_count >= local problems and state == needs_attention.
    let status: Value = client
        .get(api_url("/status"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(status["state"], "needs_attention");
    assert_eq!(status["review_count"], 1);
    assert_eq!(status["problems"].as_array().unwrap().len(), 1);
    assert_ne!(status["agents"].as_array().unwrap().len(), 0);

    // /review merges hub's 2 items + 1 local machine notice -> 3 items total, 1 bring_in.
    let review: Value = client
        .get(api_url("/review"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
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
        let r = client
            .post(api_url("/review/bring-in"))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .json(&bad)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_REQUEST, "{bad}");
    }

    // Valid 1-click bring-in bridges cleanly to `bring_in`.
    let brought: Value = client
        .post(api_url("/review/bring-in"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "ids": ["skill:handcrafted"] }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(brought["brought_in"], json!(["skill:handcrafted"]));
}

#[tokio::test]
#[allow(clippy::too_many_lines)]
async fn power_up_open_hub_validates_paths_falls_back_to_web_and_focuses_desktop_socket() {
    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());

    // 1. Web fallback when no desktop socket or binary exists.
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths.clone(),
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.gateway_override = Some((
        "https://hub.example.test".to_owned(),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.desktop_open_override = Some(DesktopOpenConfig {
        socket_candidates: vec![tmp.path().join("missing.sock")],
        binary_candidates: vec![tmp.path().join("missing-bin")],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    });
    let overlay_router = app(Arc::new(state));
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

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
        let r = client
            .post(api_url("/open-hub"))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .json(&json!({ "path": bad_path }))
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_REQUEST, "{bad_path}");
    }

    // Valid relative path falls back to web URL when desktop isn't present.
    let web_res: Value = client
        .post(api_url("/open-hub"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "path": "/skills" }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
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

    let listener_unsafe = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port_unsafe = listener_unsafe.local_addr().unwrap().port();
    let identity_unsafe = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token_unsafe = identity_unsafe.api_token().to_owned();
    let mut state_unsafe = OverlayState::with_parts(
        paths.clone(),
        identity_unsafe,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port_unsafe),
        overlay_port_unsafe,
    )
    .unwrap();
    state_unsafe.gateway_override = Some((
        "https://hub.example.test".to_owned(),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state_unsafe.desktop_open_override = Some(DesktopOpenConfig {
        socket_candidates: vec![unsafe_sock, symlink_sock],
        binary_candidates: vec![],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    });
    let _handle_unsafe = tokio::spawn(async move {
        let _ = axum::serve(listener_unsafe, app(Arc::new(state_unsafe))).await;
    });
    let refused_res: Value = client
        .post(format!(
            "http://127.0.0.1:{overlay_port_unsafe}/__mixtape__/api/open-hub"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token_unsafe}"))
        .json(&json!({ "path": "/skills" }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(refused_res["opened"], "web");

    // 3. prefer_browser_if_cold skips cold Desktop launch so path-critical URLs are never dropped,
    //    while normal cold launch spawns & reaps the binary and returns `url` alongside.
    let fake_bin = safe_dir.join("mixtape-desktop");
    std::fs::write(&fake_bin, "#!/bin/sh\nexit 0\n").unwrap();
    std::fs::set_permissions(&fake_bin, std::fs::Permissions::from_mode(0o755)).unwrap();
    let listener_cold = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port_cold = listener_cold.local_addr().unwrap().port();
    let identity_cold = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token_cold = identity_cold.api_token().to_owned();
    let mut state_cold = OverlayState::with_parts(
        paths.clone(),
        identity_cold,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port_cold),
        overlay_port_cold,
    )
    .unwrap();
    state_cold.gateway_override = Some((
        "https://hub.example.test".to_owned(),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state_cold.desktop_open_override = Some(DesktopOpenConfig {
        socket_candidates: vec![],
        binary_candidates: vec![fake_bin],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    });
    let _handle_cold = tokio::spawn(async move {
        let _ = axum::serve(listener_cold, app(Arc::new(state_cold))).await;
    });

    let cold_browser: Value = client
        .post(format!(
            "http://127.0.0.1:{overlay_port_cold}/__mixtape__/api/open-hub"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token_cold}"))
        .json(&json!({ "path": "/mcp/connect/tok_123", "prefer_browser_if_cold": true }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(cold_browser["opened"], "web");
    assert_eq!(
        cold_browser["url"],
        "https://hub.example.test/mcp/connect/tok_123"
    );

    #[cfg(not(target_os = "macos"))]
    {
        let cold_launch: Value = client
            .post(format!(
                "http://127.0.0.1:{overlay_port_cold}/__mixtape__/api/open-hub"
            ))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token_cold}"))
            .json(&json!({ "path": "/skills" }))
            .send()
            .await
            .unwrap()
            .json()
            .await
            .unwrap();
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

    let listener2 = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port2 = listener2.local_addr().unwrap().port();
    let identity2 = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token2 = identity2.api_token().to_owned();
    let mut state2 = OverlayState::with_parts(
        paths,
        identity2,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port2),
        overlay_port2,
    )
    .unwrap();
    state2.gateway_override = Some((
        "https://hub.example.test".to_owned(),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state2.desktop_open_override = Some(DesktopOpenConfig {
        socket_candidates: vec![sock_path],
        binary_candidates: vec![],
        #[cfg(not(target_os = "macos"))]
        search_path: false,
    });
    let overlay_router2 = app(Arc::new(state2));
    let _handle2 = tokio::spawn(async move {
        let _ = axum::serve(listener2, overlay_router2).await;
    });

    // Query-string path is not sent over the control socket; falls back to web.
    let query_res: Value = client
        .post(format!(
            "http://127.0.0.1:{overlay_port2}/__mixtape__/api/open-hub"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token2}"))
        .json(&json!({ "path": "/skills?outside=1" }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(query_res["opened"], "web");
    assert_eq!(
        query_res["url"],
        "https://hub.example.test/skills?outside=1"
    );

    let focus_res: Value = client
        .post(format!(
            "http://127.0.0.1:{overlay_port2}/__mixtape__/api/open-hub"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token2}"))
        .json(&json!({ "path": "/mcp/connect/tok_123", "prefer_browser_if_cold": true }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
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
#[allow(clippy::too_many_lines)]
async fn power_up_artifacts_subagents_and_mcp_secret_link() {
    // 1. Enabled hub mock (Artifacts + Subagents + MCP secret link).
    let gw_log = Arc::new(MockGatewayCalls::default());
    let gw_router = Router::new()
        .route("/gateway/mixtape", post(mock_gateway_handler))
        .with_state(Arc::clone(&gw_log));
    let (gw_port, _gw_handle) = spawn_router(gw_router).await;

    let tmp = tempfile::tempdir().unwrap();
    let paths = Paths::new(tmp.path());
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port = listener.local_addr().unwrap().port();
    let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token = identity.api_token().to_owned();

    let mut state = OverlayState::with_parts(
        paths.clone(),
        identity,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port),
        overlay_port,
    )
    .unwrap();
    state.gateway_override = Some((
        format!("http://127.0.0.1:{gw_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    state.disable_local_sync = true;
    let overlay_router = app(Arc::new(state));
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

    // Artifacts list, read (with comments), promote (valid + validation rejection).
    let arts: Value = client
        .get(api_url("/artifacts"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(arts["enabled"], true);
    assert_eq!(arts["count"], 1);
    assert!(arts["hub_url"].as_str().unwrap().ends_with("/artifacts"));

    let art_detail: Value = client
        .get(api_url("/artifacts/q3-report"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(art_detail["unresolved_comments"], 1);
    assert_eq!(art_detail["comments"].as_array().unwrap().len(), 1);
    assert!(
        art_detail["hub_url"]
            .as_str()
            .unwrap()
            .ends_with("/artifacts/q3-report")
    );

    let bad_promote = client
        .post(api_url("/artifacts/q3-report/promote"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "version": 0 }))
        .send()
        .await
        .unwrap();
    assert_eq!(bad_promote.status(), StatusCode::BAD_REQUEST);

    let ok_promote: Value = client
        .post(api_url("/artifacts/q3-report/promote"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "version": 2 }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(ok_promote["artifact"]["live"], 2);

    // Subagents list, read, upsert, delete.
    let subs: Value = client
        .get(api_url("/subagents"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(subs["enabled"], true);
    assert_eq!(subs["count"], 1);

    let sub_read: Value = client
        .get(api_url("/subagents/code-reviewer"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(sub_read["name"], "code-reviewer");

    let sub_put = client
        .put(api_url("/subagents/code-reviewer"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "content": "---\nname: code-reviewer\ndescription: Updated\n---\nBody\n" }))
        .send()
        .await
        .unwrap();
    assert_eq!(sub_put.status(), StatusCode::OK);

    let sub_del = client
        .delete(api_url("/subagents/code-reviewer"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(sub_del.status(), StatusCode::OK);

    // MCP secret-link validation + valid key_name / oauth_server bridging.
    for bad in [
        json!({}),
        json!({ "key_name": "a", "oauth_server": "b" }),
        json!({ "key_name": "BAD KEY!" }),
        json!({ "oauth_server": "../escape" }),
    ] {
        let r = client
            .post(api_url("/mcp/secret-link"))
            .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
            .header(header::AUTHORIZATION, format!("Bearer {token}"))
            .json(&bad)
            .send()
            .await
            .unwrap();
        assert_eq!(r.status(), StatusCode::BAD_REQUEST, "{bad}");
    }

    let link_res: Value = client
        .post(api_url("/mcp/secret-link"))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .json(&json!({ "key_name": "search_api_key", "note": "From overlay" }))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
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
    let listener2 = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let overlay_port2 = listener2.local_addr().unwrap().port();
    let identity2 = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
    let token2 = identity2.api_token().to_owned();
    let mut state2 = OverlayState::with_parts(
        paths,
        identity2,
        UpstreamOrigin::fixed("http://127.0.0.1:1", overlay_port2),
        overlay_port2,
    )
    .unwrap();
    state2.gateway_override = Some((
        format!("http://127.0.0.1:{off_port}"),
        Zeroizing::new("atg_test_gateway_token".to_owned()),
    ));
    let overlay_router2 = app(Arc::new(state2));
    let _handle2 = tokio::spawn(async move {
        let _ = axum::serve(listener2, overlay_router2).await;
    });

    let arts_off: Value = client
        .get(format!(
            "http://127.0.0.1:{overlay_port2}/__mixtape__/api/artifacts"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token2}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(arts_off["enabled"], false);
    assert_eq!(arts_off["artifacts"], json!([]));

    let subs_off: Value = client
        .get(format!(
            "http://127.0.0.1:{overlay_port2}/__mixtape__/api/subagents"
        ))
        .header(header::ORIGIN, T3_DESKTOP_ORIGIN)
        .header(header::AUTHORIZATION, format!("Bearer {token2}"))
        .send()
        .await
        .unwrap()
        .json()
        .await
        .unwrap();
    assert_eq!(subs_off["enabled"], false);
    assert_eq!(subs_off["subagents"], json!([]));
}

#[test]
fn overlay_js_never_wipes_tab_caches_and_guards_all_list_renderers_for_swr() {
    let js = include_str!("../../assets/t3-overlay/overlay.js");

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
        js.contains("this.inFlightTabs = new Map()"),
        "overlay.js must deduplicate in-flight tab loads"
    );
    assert!(
        js.contains("TAB_STALE_MS = 15_000"),
        "overlay.js must use 15s SWR freshness window"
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
        js.contains("this.detailVersions = new Map()") && !js.contains("inFlightDetails"),
        "overlay.js must guard detail SWR refreshes with detailVersions and drop dead inFlightDetails"
    );
}
