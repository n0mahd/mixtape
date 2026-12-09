//! Loopback JSON API (`/__mixtape__/api/*`) for the T3 Code Shadow-DOM overlay.
//!
//! Security boundary:
//! - `Host` must be `127.0.0.1:<port>` or `localhost:<port>`.
//! - `Origin` when present must be `t3code://app`, `t3code-dev://app`, `http://127.0.0.1:<port>`,
//!   or `http://localhost:<port>` (echoed back verbatim in `Access-Control-Allow-Origin`, never
//!   `*`); any other `Origin` returns `403`.
//! - When `Origin` is absent and `Sec-Fetch-Site` is present, non-`OPTIONS` requests are accepted
//!   only with `Sec-Fetch-Site: same-origin` (no `Access-Control-Allow-Origin` emitted); all other
//!   values (`cross-site`, `same-site`, `none`) and `OPTIONS` return `403`.
//! - When both `Origin` and `Sec-Fetch-Site` are absent on a validated loopback `Host`, this
//!   matches production T3 Code Desktop's `stripDesktopOriginHeaders` (`webRequest` hook on
//!   `http://*/*`), which strips `Origin` and `Sec-Fetch-*` while Chromium's `t3code://app`
//!   renderer still enforces CORS. For this path, `OPTIONS` preflight requires
//!   `Access-Control-Request-Method` and emits `Access-Control-Allow-Origin: t3code://app` (never
//!   `*`), and non-`OPTIONS` requests still require constant-time 256-bit `Authorization: Bearer`
//!   auth while emitting `Access-Control-Allow-Origin: t3code://app`. This remains fail-closed
//!   against browser origins because web JS cannot strip `Origin`/`Sec-Fetch-Site` on cross-origin
//!   fetches, `ACAO` is pinned strictly to `t3code://app`, and all API handlers require the
//!   ephemeral Bearer token.
//! - `OPTIONS` preflight echoes `Access-Control-Allow-Private-Network: true` when requested
//!   (Chromium/Electron Private Network Access) and varies on both `Origin` and
//!   `Access-Control-Request-Private-Network`.
//! - Every non-`OPTIONS` request must present `Authorization: Bearer <ephemeral-token>`,
//!   verified in constant time.
//! - All reads and writes bridge cleanly to Mixtape's existing `/gateway/mixtape` MCP
//!   endpoint using this machine's `0600` gateway token — preserving the content scanner,
//!   secret refusal, git commit, background sync, and passkey-only hooks/secrets invariants.

use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use axum::Json;
use axum::Router;
use axum::extract::{Path, Query, Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use serde::Deserialize;
use serde_json::{Value, json};
use zeroize::Zeroizing;

use crate::config::{Config, State as ClientState};
use crate::{daemon, gateway, last, mcp_proxy};

use super::OverlayState;

/// Exact Origin sent by T3 Code's Electron custom protocol (`t3code://app`).
pub const T3_DESKTOP_ORIGIN: &str = "t3code://app";
/// Exact Origin sent by T3 Code Desktop development builds (`t3code-dev://app`).
pub const T3_DESKTOP_DEV_ORIGIN: &str = "t3code-dev://app";

/// Builds the `/__mixtape__/api` router wrapped in the strict Host/Origin/Bearer gate.
pub(crate) fn router(state: Arc<OverlayState>) -> Router {
    let routes = Router::new()
        .route("/status", get(get_status))
        .route("/skills", get(list_skills))
        .route(
            "/skills/{scope}/{name}",
            get(read_skill).put(upsert_skill).delete(delete_skill),
        )
        .route("/memory", get(list_memory))
        .route("/memory/{*name}", get(read_memory).put(upsert_memory))
        .route("/instructions", get(list_instructions))
        .route(
            "/instructions/{scope}/{file}",
            get(read_instruction).put(upsert_instruction),
        )
        .route("/hooks", get(list_hooks))
        .route("/hooks/{scope}/{name}", get(read_hook))
        .route("/mcp", get(list_mcp))
        .route("/sync", post(trigger_sync))
        .fallback(api_not_found)
        .with_state(Arc::clone(&state));

    routes.layer(axum::middleware::from_fn_with_state(state, api_gate))
}

async fn api_not_found() -> Response {
    json_error(StatusCode::NOT_FOUND, "Unknown Mixtape overlay API route.")
}

/// Validates `Host`, `Origin`, CORS/PNA preflight, and constant-time Bearer authentication.
async fn api_gate(State(state): State<Arc<OverlayState>>, req: Request, next: Next) -> Response {
    let port = state.port();
    let headers = req.headers();

    if !host_allowed(headers, port) {
        return json_error(StatusCode::FORBIDDEN, "Invalid Host header.");
    }
    let origin = match headers.get(header::ORIGIN) {
        Some(_) => {
            let Some(allowed) = allowed_origin(headers, port) else {
                return json_error(StatusCode::FORBIDDEN, "Origin not allowed.");
            };
            Some(allowed)
        }
        None if headers.contains_key("sec-fetch-site") => {
            if *req.method() != Method::OPTIONS && is_same_origin_fetch(headers) {
                None
            } else {
                return json_error(StatusCode::FORBIDDEN, "Origin not allowed.");
            }
        }
        // Production T3 Code Desktop installs `stripDesktopOriginHeaders` on `http://*/*`,
        // stripping `Origin` and `Sec-Fetch-*` while Chromium's `t3code://app` renderer still
        // enforces CORS. Pin `Access-Control-Allow-Origin` strictly to `T3_DESKTOP_ORIGIN`
        // (never `*`), require `Access-Control-Request-Method` on stripped-origin `OPTIONS`,
        // and still require the constant-time 256-bit Bearer token on every non-`OPTIONS` call.
        None => {
            if *req.method() == Method::OPTIONS && !has_cors_request_method(headers) {
                return json_error(StatusCode::FORBIDDEN, "Origin not allowed.");
            }
            Some(T3_DESKTOP_ORIGIN.to_owned())
        }
    };

    if *req.method() == Method::OPTIONS {
        let mut res = StatusCode::NO_CONTENT.into_response();
        apply_cors(res.headers_mut(), origin.as_deref());
        res.headers_mut().insert(
            header::VARY,
            HeaderValue::from_static("Origin, Access-Control-Request-Private-Network"),
        );
        if requests_private_network(headers) {
            res.headers_mut().insert(
                "access-control-allow-private-network",
                HeaderValue::from_static("true"),
            );
        }
        res.headers_mut().insert(
            header::ACCESS_CONTROL_ALLOW_METHODS,
            HeaderValue::from_static("GET, POST, PUT, DELETE, OPTIONS"),
        );
        res.headers_mut().insert(
            header::ACCESS_CONTROL_ALLOW_HEADERS,
            HeaderValue::from_static("Authorization, Content-Type"),
        );
        res.headers_mut().insert(
            header::ACCESS_CONTROL_MAX_AGE,
            HeaderValue::from_static("600"),
        );
        return res;
    }

    let token_ok = bearer_token(headers).is_some_and(|tok| state.identity.verify_api_token(tok));
    if !token_ok {
        let mut res = json_error(
            StatusCode::UNAUTHORIZED,
            "Missing or invalid overlay token.",
        );
        apply_cors(res.headers_mut(), origin.as_deref());
        return res;
    }

    let mut res = next.run(req).await;
    apply_cors(res.headers_mut(), origin.as_deref());
    res
}

pub(crate) fn host_allowed(headers: &HeaderMap, port: u16) -> bool {
    let Some(host) = headers.get(header::HOST).and_then(|v| v.to_str().ok()) else {
        return false;
    };
    host == format!("127.0.0.1:{port}") || host == format!("localhost:{port}")
}

pub(crate) fn is_same_origin_fetch(headers: &HeaderMap) -> bool {
    headers
        .get("sec-fetch-site")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.eq_ignore_ascii_case("same-origin"))
}

fn has_cors_request_method(headers: &HeaderMap) -> bool {
    headers
        .get(header::ACCESS_CONTROL_REQUEST_METHOD)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| !v.trim().is_empty())
}

fn requests_private_network(headers: &HeaderMap) -> bool {
    headers
        .get("access-control-request-private-network")
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.trim().eq_ignore_ascii_case("true"))
}

fn validate_segment(val: &str, label: &str) -> Result<(), String> {
    let trimmed = val.trim();
    if trimmed.is_empty()
        || trimmed.len() > 256
        || trimmed == "."
        || trimmed == ".."
        || trimmed.contains(['/', '\\'])
        || trimmed.chars().any(char::is_control)
    {
        return Err(format!("Invalid {label}."));
    }
    Ok(())
}

fn validate_rel_path(val: &str, label: &str) -> Result<String, String> {
    let cleaned = val.trim().trim_start_matches('/');
    if cleaned.is_empty()
        || cleaned.len() > 512
        || cleaned.contains('\\')
        || cleaned.chars().any(char::is_control)
        || cleaned
            .split('/')
            .any(|seg| seg.is_empty() || seg == "." || seg == "..")
    {
        return Err(format!("Invalid {label}."));
    }
    Ok(cleaned.to_owned())
}

fn allowed_origin(headers: &HeaderMap, port: u16) -> Option<String> {
    let origin = headers.get(header::ORIGIN)?.to_str().ok()?;
    if origin == T3_DESKTOP_ORIGIN
        || origin == T3_DESKTOP_DEV_ORIGIN
        || origin == format!("http://127.0.0.1:{port}")
        || origin == format!("http://localhost:{port}")
    {
        Some(origin.to_owned())
    } else {
        None
    }
}

fn bearer_token(headers: &HeaderMap) -> Option<&str> {
    let value = headers.get(header::AUTHORIZATION)?.to_str().ok()?;
    let (scheme, token) = value.split_once(' ')?;
    if !scheme.eq_ignore_ascii_case("bearer") {
        return None;
    }
    let token = token.trim();
    (!token.is_empty()).then_some(token)
}

fn apply_cors(headers: &mut HeaderMap, origin: Option<&str>) {
    if let Some(origin) = origin
        && let Ok(val) = HeaderValue::from_str(origin)
    {
        headers.insert(header::ACCESS_CONTROL_ALLOW_ORIGIN, val);
    }
    headers.insert(header::VARY, HeaderValue::from_static("Origin"));
    headers.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    headers.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
}

fn json_error(status: StatusCode, message: impl Into<String>) -> Response {
    (status, Json(json!({ "error": message.into() }))).into_response()
}

/// Resolves `(hub_origin, gateway_token)` from explicit test overrides or local client files.
fn resolve_gateway(state: &OverlayState) -> Result<(String, Zeroizing<String>), String> {
    if let Some((hub, token)) = &state.gateway_override {
        return Ok((hub.trim_end_matches('/').to_owned(), token.clone()));
    }
    let config = Config::load(&state.paths.config)?;
    let token_path = state.paths.home.join(gateway::DIR).join("token");
    let raw = Zeroizing::new(std::fs::read_to_string(&token_path).map_err(|_| {
        "No gateway token on this machine yet. Run `mxtp run` after pairing.".to_owned()
    })?);
    let token = Zeroizing::new(raw.trim().to_owned());
    if token.is_empty() {
        return Err("Gateway token file is empty. Run `mxtp run`.".to_owned());
    }
    Ok((config.hub.trim_end_matches('/').to_owned(), token))
}

fn resolve_hub_origin(state: &OverlayState) -> Option<String> {
    if let Some((hub, _)) = &state.gateway_override {
        return Some(hub.trim_end_matches('/').to_owned());
    }
    Config::load(&state.paths.config)
        .ok()
        .map(|c| c.hub.trim_end_matches('/').to_owned())
}

enum GatewayError {
    Unconfigured(String),
    Unreachable(String),
    Tool { status: StatusCode, message: String },
}

impl GatewayError {
    fn into_response(self) -> Response {
        match self {
            Self::Unconfigured(msg) => json_error(StatusCode::SERVICE_UNAVAILABLE, msg),
            Self::Unreachable(msg) => json_error(StatusCode::BAD_GATEWAY, msg),
            Self::Tool { status, message } => json_error(status, message),
        }
    }
}

/// Calls a single tool on `<hub>/gateway/mixtape` via MCP Streamable HTTP (JSON-RPC 2.0).
async fn call_mcp_tool(
    state: &OverlayState,
    tool: &str,
    arguments: Value,
    timeout: Duration,
) -> Result<Value, GatewayError> {
    let (hub, token) = resolve_gateway(state).map_err(GatewayError::Unconfigured)?;
    let url = format!("{hub}/gateway/mixtape");
    let body = json!({
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/call",
        "params": {
            "name": tool,
            "arguments": arguments,
        }
    });

    let auth_header = Zeroizing::new(format!("Bearer {}", token.as_str()));
    let resp = state
        .http
        .post(&url)
        .timeout(timeout)
        .header("Authorization", auth_header.as_str())
        .header("Content-Type", "application/json")
        .header("Accept", "application/json, text/event-stream")
        .json(&body)
        .send()
        .await
        .map_err(|e| {
            GatewayError::Unreachable(format!("Couldn't reach Mixtape hub: {}", e.without_url()))
        })?;

    let status = resp.status();
    let sse = resp
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|t| t.starts_with("text/event-stream"));
    let text = resp.text().await.unwrap_or_default();

    if status == StatusCode::UNAUTHORIZED {
        return Err(GatewayError::Tool {
            status: StatusCode::BAD_GATEWAY,
            message: "This machine's gateway token was rejected by the hub. Run `mxtp status`."
                .to_owned(),
        });
    }
    if !status.is_success() {
        let msg = text.trim();
        return Err(GatewayError::Unreachable(if msg.is_empty() {
            format!("Mixtape hub returned HTTP {status}.")
        } else {
            msg.to_owned()
        }));
    }

    parse_mcp_response(&text, sse)
}

fn parse_mcp_response(text: &str, sse: bool) -> Result<Value, GatewayError> {
    let messages = mcp_proxy::extract_messages(text, sse);
    let Some(first) = messages.first() else {
        return Err(GatewayError::Unreachable(
            "Empty response from Mixtape gateway.".to_owned(),
        ));
    };
    let parsed: Value = serde_json::from_str(first).map_err(|_| {
        GatewayError::Unreachable("Invalid JSON-RPC response from Mixtape gateway.".to_owned())
    })?;

    if let Some(err) = parsed.get("error") {
        let code = err.get("code").and_then(Value::as_i64).unwrap_or(-32603);
        let msg = err
            .get("message")
            .and_then(Value::as_str)
            .unwrap_or("Gateway error.");
        let http_status = if code == -32602 {
            StatusCode::BAD_REQUEST
        } else {
            StatusCode::BAD_GATEWAY
        };
        return Err(GatewayError::Tool {
            status: http_status,
            message: msg.to_owned(),
        });
    }

    let result = parsed.get("result").ok_or_else(|| {
        GatewayError::Unreachable("Missing result from Mixtape gateway.".to_owned())
    })?;
    let is_error = result
        .get("isError")
        .and_then(Value::as_bool)
        .unwrap_or(false);
    let content_text = result
        .get("content")
        .and_then(Value::as_array)
        .and_then(|arr| arr.first())
        .and_then(|item| item.get("text"))
        .and_then(Value::as_str)
        .unwrap_or("");

    if is_error {
        let lower = content_text.to_ascii_lowercase();
        let http_status = if lower.contains("not found") {
            StatusCode::NOT_FOUND
        } else {
            StatusCode::UNPROCESSABLE_ENTITY
        };
        return Err(GatewayError::Tool {
            status: http_status,
            message: if content_text.trim().is_empty() {
                "Mixtape refused this request.".to_owned()
            } else {
                content_text.to_owned()
            },
        });
    }

    serde_json::from_str(content_text).or_else(|_| Ok(json!({ "text": content_text })))
}

async fn build_status(state: &OverlayState) -> Value {
    let config = Config::load(&state.paths.config).ok();
    let local_state = ClientState::load(&state.paths.state).ok();
    let last_update = last::LastUpdate::load(&state.paths.last_update);
    let local_problems: Vec<String> = last_update.map_or_else(Vec::new, |u| u.problems);
    let syncing = state.syncing.load(Ordering::SeqCst);

    let hub_url = resolve_hub_origin(state).unwrap_or_default();
    let machine = config
        .as_ref()
        .map_or_else(String::new, |c| c.machine.clone());
    let local_release = local_state.as_ref().and_then(|s| s.last_applied);
    let contact_error = local_state
        .as_ref()
        .and_then(|s| s.last_contact_error.as_ref())
        .map(|e| e.kind);

    let hub_status = call_mcp_tool(state, "mixtape_status", json!({}), Duration::from_secs(4))
        .await
        .ok();
    let hub_reachable = hub_status.is_some();

    let hub_release = hub_status
        .as_ref()
        .and_then(|v| v.get("latest_update"))
        .and_then(Value::as_u64);
    let hub_review_count = hub_status
        .as_ref()
        .and_then(|v| v.pointer("/counts/pending_review_items/total"))
        .and_then(Value::as_u64)
        .unwrap_or(0);

    let counts = hub_status.as_ref().map(|v| {
        json!({
            "skills": v.pointer("/counts/skills/total").and_then(Value::as_u64).unwrap_or(0),
            "instructions": v.pointer("/counts/instructions").and_then(Value::as_u64).unwrap_or(0),
            "memory": v.pointer("/counts/memory").and_then(Value::as_u64).unwrap_or(0),
            "hooks": v.pointer("/counts/hooks").and_then(Value::as_u64).unwrap_or(0),
            "mcp": v.pointer("/counts/mcp_servers/total").and_then(Value::as_u64).unwrap_or(0),
        })
    });

    let review_count = if hub_reachable {
        hub_review_count
    } else {
        local_problems.len() as u64
    };

    let paired = config.is_some() || state.gateway_override.is_some();
    let status_word = if syncing {
        "syncing"
    } else if !paired || !hub_reachable {
        "offline"
    } else if !local_problems.is_empty() || review_count > 0 {
        "needs_attention"
    } else {
        "synced"
    };

    json!({
        "state": status_word,
        "release": local_release.or(hub_release),
        "latest_update": hub_release,
        "hub_url": hub_url,
        "machine": machine,
        "review_count": review_count,
        "problems": local_problems,
        "contact_error": contact_error,
        "hub_reachable": hub_reachable,
        "counts": counts,
    })
}

async fn get_status(State(state): State<Arc<OverlayState>>) -> Response {
    Json(build_status(&state).await).into_response()
}

#[derive(Deserialize, Default)]
struct ScopeQuery {
    scope: Option<String>,
    file: Option<String>,
}

async fn list_skills(
    State(state): State<Arc<OverlayState>>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    let args = match q.scope {
        Some(s) if !s.trim().is_empty() => json!({ "scope": s }),
        _ => json!({}),
    };
    match call_mcp_tool(&state, "list_skills", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn read_skill(
    State(state): State<Arc<OverlayState>>,
    Path((scope, name)): Path<(String, String)>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "skill name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let mut args = json!({ "scope": scope, "name": name });
    if let Some(file) = q.file.filter(|f| !f.trim().is_empty()) {
        match validate_rel_path(&file, "file path") {
            Ok(clean) => args["file"] = Value::String(clean),
            Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
        }
    }
    match call_mcp_tool(&state, "read_skill", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

#[derive(Deserialize)]
struct UpsertSkillBody {
    content: String,
    #[serde(default)]
    files: Option<Vec<Value>>,
}

async fn upsert_skill(
    State(state): State<Arc<OverlayState>>,
    Path((scope, name)): Path<(String, String)>,
    Json(body): Json<UpsertSkillBody>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "skill name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let mut args = json!({
        "scope": scope,
        "name": name,
        "content": body.content,
    });
    if let Some(files) = body.files {
        args["files"] = Value::Array(files);
    }
    match call_mcp_tool(&state, "upsert_skill", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn delete_skill(
    State(state): State<Arc<OverlayState>>,
    Path((scope, name)): Path<(String, String)>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "skill name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let args = json!({ "scope": scope, "name": name });
    match call_mcp_tool(&state, "delete_skill", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

#[derive(Deserialize, Default)]
struct MemoryQuery {
    kind: Option<String>,
    host: Option<String>,
    query: Option<String>,
}

async fn list_memory(
    State(state): State<Arc<OverlayState>>,
    Query(q): Query<MemoryQuery>,
) -> Response {
    let mut map = serde_json::Map::new();
    if let Some(k) = q.kind.filter(|s| !s.trim().is_empty()) {
        map.insert("kind".to_owned(), Value::String(k));
    }
    if let Some(h) = q.host.filter(|s| !s.trim().is_empty()) {
        map.insert("host".to_owned(), Value::String(h));
    }
    if let Some(s) = q.query.filter(|s| !s.trim().is_empty()) {
        map.insert("query".to_owned(), Value::String(s));
    }
    match call_mcp_tool(
        &state,
        "list_memory",
        Value::Object(map),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn read_memory(State(state): State<Arc<OverlayState>>, Path(name): Path<String>) -> Response {
    let name = match validate_rel_path(&name, "memory note name") {
        Ok(clean) => clean,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
    };
    let args = json!({ "name": name });
    match call_mcp_tool(&state, "read_memory", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

#[derive(Deserialize)]
struct ContentBody {
    content: String,
}

async fn upsert_memory(
    State(state): State<Arc<OverlayState>>,
    Path(name): Path<String>,
    Json(body): Json<ContentBody>,
) -> Response {
    let name = match validate_rel_path(&name, "memory note name") {
        Ok(clean) => clean,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
    };
    let args = json!({ "name": name, "content": body.content });
    match call_mcp_tool(&state, "upsert_memory", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn list_instructions(
    State(state): State<Arc<OverlayState>>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    let args = match q.scope {
        Some(s) if !s.trim().is_empty() => json!({ "scope": s }),
        _ => json!({}),
    };
    match call_mcp_tool(&state, "list_instructions", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn read_instruction(
    State(state): State<Arc<OverlayState>>,
    Path((scope, file)): Path<(String, String)>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&file, "instruction file"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let args = json!({ "scope": scope, "file": file });
    match call_mcp_tool(&state, "read_instruction", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn upsert_instruction(
    State(state): State<Arc<OverlayState>>,
    Path((scope, file)): Path<(String, String)>,
    Json(body): Json<ContentBody>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&file, "instruction file"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let args = json!({ "scope": scope, "file": file, "content": body.content });
    match call_mcp_tool(&state, "upsert_instruction", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn list_hooks(
    State(state): State<Arc<OverlayState>>,
    Query(q): Query<ScopeQuery>,
) -> Response {
    let args = match q.scope {
        Some(s) if !s.trim().is_empty() => json!({ "scope": s }),
        _ => json!({}),
    };
    match call_mcp_tool(&state, "list_hooks", args, Duration::from_secs(20)).await {
        Ok(mut v) => {
            if let Some(hub) = resolve_hub_origin(&state)
                && let Some(obj) = v.as_object_mut()
            {
                obj.insert("hub_url".to_owned(), Value::String(format!("{hub}/hooks")));
            }
            Json(v).into_response()
        }
        Err(e) => e.into_response(),
    }
}

async fn read_hook(
    State(state): State<Arc<OverlayState>>,
    Path((scope, name)): Path<(String, String)>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "hook name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let args = json!({ "scope": scope, "name": name });
    match call_mcp_tool(&state, "read_hook", args, Duration::from_secs(20)).await {
        Ok(mut v) => {
            if let Some(hub) = resolve_hub_origin(&state)
                && let Some(obj) = v.as_object_mut()
            {
                obj.insert("hub_url".to_owned(), Value::String(format!("{hub}/hooks")));
            }
            Json(v).into_response()
        }
        Err(e) => e.into_response(),
    }
}

async fn list_mcp(State(state): State<Arc<OverlayState>>) -> Response {
    match call_mcp_tool(
        &state,
        "list_mcp_servers",
        json!({}),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(mut v) => {
            if let Some(hub) = resolve_hub_origin(&state)
                && let Some(obj) = v.as_object_mut()
            {
                obj.insert("hub_url".to_owned(), Value::String(format!("{hub}/mcp")));
            }
            Json(v).into_response()
        }
        Err(e) => e.into_response(),
    }
}

async fn trigger_sync(State(state): State<Arc<OverlayState>>) -> Response {
    if state
        .syncing
        .compare_exchange(false, true, Ordering::SeqCst, Ordering::SeqCst)
        .is_err()
    {
        return Json(json!({
            "triggered": false,
            "mode": "already_running",
            "status": build_status(&state).await,
        }))
        .into_response();
    }

    let mode = if state.disable_local_sync {
        "refresh"
    } else {
        let socket = daemon::socket_path(&state.paths, daemon::runtime_dir().as_deref());
        if daemon::poke(&socket).is_ok() {
            "daemon"
        } else {
            let state_bg = Arc::clone(&state);
            tokio::task::spawn_blocking(move || {
                if let Ok(exe) = std::env::current_exe() {
                    let _ = std::process::Command::new(exe)
                        .arg("run")
                        .stdin(std::process::Stdio::null())
                        .stdout(std::process::Stdio::null())
                        .stderr(std::process::Stdio::null())
                        .status();
                }
                state_bg.syncing.store(false, Ordering::SeqCst);
            });
            return Json(json!({
                "triggered": true,
                "mode": "run",
                "status": build_status(&state).await,
            }))
            .into_response();
        }
    };

    state.syncing.store(false, Ordering::SeqCst);
    Json(json!({
        "triggered": true,
        "mode": mode,
        "status": build_status(&state).await,
    }))
    .into_response()
}
