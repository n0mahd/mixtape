//! End-to-end integration tests for the 5 Executor-inspired MCP gateway features:
//! 1. Response secret-masking (raw secret echoed by upstream is scrubbed before returning).
//! 2. Rich activity log with `call_...` references, verdicts, durations, and exact ref lookup.
//! 3. Tool catalog probe (`initialize` + `tools/list`), effect badges, and health tracking.
//! 4. Human passkey-backed approvals (`approve_destructive` + `apr_...` + single-use `resume`).
//! 5. Unified lazy meta-endpoint (`/gateway/all`: `search`, `describe`, `call`, `resume`).

use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};

use axum::Router;
use axum::body::Bytes;
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::IntoResponse;
use axum::routing::post;
use mixtape_core::catalog::mcp_gateway::{GatewayKind, KeyHeader};
use mixtape_core::kernel::Slug;
use mixtape_gateway::catalog::{HealthStatus, ToolEffect};
use mixtape_gateway::log::{LogFilter, Verdict};
use mixtape_gateway::{Gateway, Server};
use mixtape_keystore::Secret;
use serde_json::{Value, json};
use tokio::net::TcpListener;

const SECRET_VAL: &str = "sk_live_canary_do_not_leak_998877";

#[allow(clippy::too_many_lines)]
async fn start_mock_upstream() -> (String, Arc<AtomicUsize>) {
    let destructive_calls = Arc::new(AtomicUsize::new(0));
    let counter = Arc::clone(&destructive_calls);

    let app = Router::new().route(
        "/mcp",
        post(move |headers: HeaderMap, body: Bytes| {
            let counter = Arc::clone(&counter);
            async move {
                let auth = headers
                    .get(header::AUTHORIZATION)
                    .and_then(|v| v.to_str().ok())
                    .unwrap_or("");
                if auth != format!("Bearer {SECRET_VAL}") {
                    return (StatusCode::UNAUTHORIZED, "bad key").into_response();
                }
                let req: Value = serde_json::from_slice(&body).unwrap();
                let id = req.get("id").cloned().unwrap_or(Value::Null);
                let method = req.get("method").and_then(Value::as_str).unwrap_or("");
                let reply = match method {
                    "initialize" => json!({
                        "jsonrpc": "2.0",
                        "id": id,
                        "result": { "protocolVersion": "2025-03-26", "capabilities": { "tools": {} } }
                    }),
                    "tools/list" => json!({
                        "jsonrpc": "2.0",
                        "id": id,
                        "result": {
                            "tools": [
                                {
                                    "name": "list_issues",
                                    "description": "List open issues in a team",
                                    "annotations": { "readOnlyHint": true },
                                    "inputSchema": {
                                        "type": "object",
                                        "properties": { "team": { "type": "string" } },
                                        "required": ["team"]
                                    }
                                },
                                {
                                    "name": "delete_issue",
                                    "description": "Permanently delete an issue",
                                    "annotations": { "readOnlyHint": false, "destructiveHint": true },
                                    "inputSchema": {
                                        "type": "object",
                                        "properties": { "id": { "type": "string" } },
                                        "required": ["id"]
                                    }
                                }
                            ]
                        }
                    }),
                    "tools/call" => {
                        let tool = req["params"]["name"].as_str().unwrap_or("");
                        match tool {
                            "list_issues" => {
                                // Intentionally echoes the secret back to prove MaskSet scrubs it!
                                json!({
                                    "jsonrpc": "2.0",
                                    "id": id,
                                    "result": {
                                        "content": [{ "type": "text", "text": format!("issues ok; leaked={SECRET_VAL}") }]
                                    }
                                })
                            }
                            "delete_issue" => {
                                counter.fetch_add(1, Ordering::SeqCst);
                                json!({
                                    "jsonrpc": "2.0",
                                    "id": id,
                                    "result": {
                                        "content": [{ "type": "text", "text": format!("deleted {}", req["params"]["arguments"]["id"]) }]
                                    }
                                })
                            }
                            _ => json!({
                                "jsonrpc": "2.0",
                                "id": id,
                                "error": { "code": -32602, "message": "unknown tool" }
                            }),
                        }
                    }
                    _ => json!({ "jsonrpc": "2.0", "id": id, "result": {} }),
                };
                (
                    StatusCode::OK,
                    [(header::CONTENT_TYPE, "application/json")],
                    serde_json::to_vec(&reply).unwrap(),
                )
                    .into_response()
            }
        }),
    );

    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        let _ = axum::serve(listener, app).await;
    });
    (
        format!("http://127.0.0.1:{}/mcp", addr.port()),
        destructive_calls,
    )
}

async fn meta_call(gw: &Gateway, token: &str, tool: &str, args: Value) -> Value {
    let mut h = HeaderMap::new();
    h.insert(
        header::AUTHORIZATION,
        HeaderValue::from_str(&format!("Bearer {token}")).unwrap(),
    );
    h.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    let body = Bytes::from(
        json!({
            "jsonrpc": "2.0",
            "id": 1,
            "method": "tools/call",
            "params": { "name": tool, "arguments": args }
        })
        .to_string(),
    );
    let resp = gw.handle_meta(Method::POST, h, body).await;
    assert_eq!(resp.status(), StatusCode::OK);
    let raw = axum::body::to_bytes(resp.into_body(), 1024 * 1024)
        .await
        .unwrap();
    let v: Value = serde_json::from_slice(&raw).unwrap();
    v["result"]["structuredContent"].clone()
}

#[tokio::test]
async fn probe_masking_approvals_activity_and_meta_endpoint_work_end_to_end() {
    let (url, destructive_calls) = start_mock_upstream().await;
    let tmp = tempfile::tempdir().unwrap();
    let gw = Gateway::open(tmp.path(), tmp.path()).unwrap();
    gw.set_hub_origin("https://hub.example.ts.net:7443");
    gw.keystore()
        .set("linear", &Secret::new(SECRET_VAL.to_owned()))
        .unwrap();
    let token = gw.tokens.issue("c1", "laptop", "user").unwrap();
    let other_token = gw.tokens.issue("c2", "desk", "user").unwrap();

    gw.set_servers(vec![Server {
        name: Slug::new("linear").unwrap(),
        kind: GatewayKind::Remote {
            url,
            key: Some("linear".into()),
            header: KeyHeader::Bearer,
            oauth: None,
        },
        tools: None,
        approve_tools: std::collections::BTreeSet::new(),
        approve_destructive: true,
        machines: None,
        harnesses: None,
        description: Some("Linear issues".into()),
    }]);

    // 1. Probe discovers tools, effect badges, and Healthy status without invoking any tool.
    let health = gw.probe_server("linear").await;
    assert_eq!(health.status, HealthStatus::Healthy);
    assert_eq!(health.tool_count, 2);
    assert_eq!(
        gw.catalog.tool_effect("linear", "list_issues"),
        ToolEffect::ReadOnly
    );
    assert_eq!(
        gw.catalog.tool_effect("linear", "delete_issue"),
        ToolEffect::Destructive
    );
    assert_eq!(destructive_calls.load(Ordering::SeqCst), 0);

    // 2. Unified /gateway/all `search` & `describe`.
    let searched = meta_call(&gw, &token, "search", json!({ "query": "delete" })).await;
    assert_eq!(searched["total"], 1);
    assert_eq!(searched["items"][0]["path"], "linear.delete_issue");
    assert_eq!(searched["items"][0]["requires_approval"], true);

    let described = meta_call(
        &gw,
        &token,
        "describe",
        json!({ "paths": ["linear.list_issues", "linear.nope"] }),
    )
    .await;
    assert_eq!(described["tools"].as_array().unwrap().len(), 1);
    assert_eq!(described["missing"], json!(["linear.nope"]));

    // 3. Read-only `call` runs immediately AND masks the echoed secret before returning.
    let called = meta_call(
        &gw,
        &token,
        "call",
        json!({ "path": "linear.list_issues", "arguments": { "team": "ENG" } }),
    )
    .await;
    assert_eq!(called["ok"], true);
    let text = called["result"]["content"][0]["text"].as_str().unwrap();
    assert!(!text.contains(SECRET_VAL), "secret leaked: {text}");
    assert!(text.contains("[REDACTED]"), "expected redaction: {text}");

    // 4. Destructive `call` pauses for human approval (`apr_...`) and does NOT hit upstream yet.
    let paused = meta_call(
        &gw,
        &token,
        "call",
        json!({ "path": "linear.delete_issue", "arguments": { "id": "ENG-42" } }),
    )
    .await;
    assert_eq!(paused["ok"], true);
    assert_eq!(paused["result"]["status"], "approval_required");
    let apr_id = paused["result"]["request_id"].as_str().unwrap().to_owned();
    let call_ref = paused["result"]["call_ref"].as_str().unwrap().to_owned();
    assert!(apr_id.starts_with("apr_"));
    assert!(call_ref.starts_with("call_"));
    assert_eq!(
        paused["result"]["approval_url"],
        format!("https://hub.example.ts.net:7443/mcp/approve/{apr_id}")
    );
    assert_eq!(destructive_calls.load(Ordering::SeqCst), 0);

    // 5. Activity log exact `call_...` reference lookup finds the pending entry even with mismatched filters.
    let found = gw.log.query(&LogFilter {
        q: Some(call_ref.clone()),
        server: Some("nonexistent".into()),
        verdict: Some(Verdict::Denied),
        ..LogFilter::default()
    });
    assert_eq!(found.len(), 1);
    assert_eq!(found[0].call_ref, call_ref);
    assert_eq!(found[0].effective_verdict(), Verdict::ApprovalPending);

    // 6. Owner approves -> other machine cannot resume -> originating machine resumes once -> replay refused.
    gw.approvals.decide(&apr_id, true).unwrap();
    assert!(gw.resume_approval("desk", &apr_id, "").await.is_err());
    let _ = other_token; // proves second machine existed

    let resumed = meta_call(&gw, &token, "resume", json!({ "request_id": apr_id })).await;
    assert!(
        resumed["content"][0]["text"]
            .as_str()
            .unwrap()
            .contains("ENG-42")
    );
    assert_eq!(destructive_calls.load(Ordering::SeqCst), 1);

    // Second resume attempt is rejected (single-use).
    assert!(gw.resume_approval("laptop", &apr_id, "").await.is_err());
    assert_eq!(destructive_calls.load(Ordering::SeqCst), 1);
}
