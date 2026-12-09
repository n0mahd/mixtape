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
use mixtape_client::t3_overlay::crypto::{
    self, OverlayIdentity, handshake_proof_payload, response_proof_payload, sha256_hex,
    verify_proof,
};
use mixtape_client::t3_overlay::proxy::{
    DESKTOP_FRONTEND_HEADER, DESKTOP_FRONTEND_KEY, DESKTOP_FRONTEND_PROOF,
    DESKTOP_FRONTEND_WATCH_PATH, OVERLAY_SCRIPT_PATH,
};
use mixtape_client::t3_overlay::{OverlayState, UpstreamOrigin, app};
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
        "upsert_memory" => (false, json!({ "ok": true, "name": args["name"] })),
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
            let key;
            try {
              key = c.createPublicKey({ key: Buffer.from(pk, 'base64url'), format: 'der', type: 'spki' });
            } catch (e) {
              if (/unsupported|unknown|invalid/i.test(String(e.message))) process.exit(42);
              throw e;
            }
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
        && output.status.code() != Some(42)
    {
        assert!(
            output.status.success(),
            "Node ML-DSA-44 verification failed: stdout={} stderr={}",
            String::from_utf8_lossy(&output.stdout),
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(String::from_utf8_lossy(&output.stdout).contains("NODE_ML_DSA_44_VERIFIED"));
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
    let state = Arc::new(state);
    let overlay_router = app(state);
    let _handle = tokio::spawn(async move {
        let _ = axum::serve(listener, overlay_router).await;
    });

    let client = reqwest::Client::new();
    let api_url = |p: &str| format!("http://127.0.0.1:{overlay_port}/__mixtape__/api{p}");

    // 1. Missing Origin -> 403, no CORS wildcard.
    let no_origin = client
        .get(api_url("/status"))
        .header(header::AUTHORIZATION, format!("Bearer {token}"))
        .send()
        .await
        .unwrap();
    assert_eq!(no_origin.status(), StatusCode::FORBIDDEN);
    assert!(
        no_origin
            .headers()
            .get(header::ACCESS_CONTROL_ALLOW_ORIGIN)
            .is_none()
    );

    // 2. Wrong Origin -> 403, no CORS header.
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

    // 5. OPTIONS preflight returns exact validated Origin (never `*`).
    let preflight = client
        .request(reqwest::Method::OPTIONS, api_url("/skills"))
        .header(header::ORIGIN, "t3code://app")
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
        "t3code://app"
    );
    let allowed_hdrs = preflight
        .headers()
        .get(header::ACCESS_CONTROL_ALLOW_HEADERS)
        .unwrap()
        .to_str()
        .unwrap();
    assert!(allowed_hdrs.contains("Authorization"));
    assert!(allowed_hdrs.contains("Content-Type"));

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
