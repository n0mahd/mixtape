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

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::sync::Arc;
use std::sync::atomic::Ordering;
use std::time::Duration;

use axum::Json;
use axum::Router;
use axum::extract::{Path as AxumPath, Query, Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::middleware::Next;
use axum::response::{IntoResponse, Response};
use axum::routing::{get, post};
use mixtape_core::distribution::is_benign_requires_skip;
use mixtape_core::kernel::HarnessKind;
use serde::Deserialize;
use serde_json::{Value, json};
use zeroize::Zeroizing;

use crate::config::{Config, State as ClientState};
use crate::{daemon, gateway, last, mcp_proxy};

use super::{DesktopOpenConfig, OverlayState};

/// Exact Origin sent by T3 Code's Electron custom protocol (`t3code://app`).
pub const T3_DESKTOP_ORIGIN: &str = "t3code://app";
/// Exact Origin sent by T3 Code Desktop development builds (`t3code-dev://app`).
pub const T3_DESKTOP_DEV_ORIGIN: &str = "t3code-dev://app";

/// Builds the `/__mixtape__/api` router wrapped in the strict Host/Origin/Bearer gate.
pub(crate) fn router(state: Arc<OverlayState>) -> Router {
    let routes = Router::new()
        .route("/status", get(get_status))
        .route("/review", get(get_review))
        .route("/review/bring-in", post(review_bring_in))
        .route("/skills", get(list_skills))
        .route("/skills/import-github", post(import_skill_from_github))
        .route(
            "/skills/{scope}/{name}",
            get(read_skill).put(upsert_skill).delete(delete_skill),
        )
        .route("/skills/{scope}/{name}/agents", post(set_skill_agents))
        .route(
            "/skills/{scope}/{name}/placement",
            post(set_skill_placement),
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
        .route("/mcp/secret-link", post(request_mcp_secret_link))
        .route("/artifacts", get(list_artifacts))
        .route("/artifacts/{slug}", get(read_artifact))
        .route("/artifacts/{slug}/promote", post(promote_artifact))
        .route("/subagents", get(list_subagents))
        .route(
            "/subagents/{name}",
            get(read_subagent)
                .put(upsert_subagent)
                .delete(delete_subagent),
        )
        .route("/sync", post(trigger_sync))
        .route("/open-hub", post(open_hub))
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

/// Loads local machine problems from `last-update.json`, omitting expected benign
/// `requires`-skipped items (optional skills whose CLI isn't installed here and unscoped
/// MCP servers whose `requires` path is missing here).
fn actionable_local_problems(path: &Path) -> Vec<String> {
    last::LastUpdate::load(path).map_or_else(Vec::new, |u| {
        u.problems
            .into_iter()
            .filter(|p| !is_benign_requires_skip(p))
            .collect()
    })
}

async fn build_status(state: &OverlayState) -> Value {
    let config = Config::load(&state.paths.config).ok();
    let local_state = ClientState::load(&state.paths.state).ok();
    let local_problems = actionable_local_problems(&state.paths.last_update);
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
            "subagents": v.pointer("/counts/subagents").and_then(Value::as_u64).unwrap_or(0),
            "mcp": v.pointer("/counts/mcp_servers/total").and_then(Value::as_u64).unwrap_or(0),
        })
    });
    let artifacts_enabled = hub_status
        .as_ref()
        .and_then(|v| v.get("artifacts_enabled"))
        .and_then(Value::as_bool);
    let subagents_enabled = hub_status
        .as_ref()
        .and_then(|v| v.get("subagents_enabled"))
        .and_then(Value::as_bool);

    let local_problem_count = local_problems.len() as u64;
    let review_count = if hub_reachable {
        hub_review_count.max(local_problem_count)
    } else {
        local_problem_count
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

    let agents: Vec<Value> = HarnessKind::agents()
        .map(|k| json!({ "id": k.id(), "name": k.display_name() }))
        .collect();

    json!({
        "state": status_word,
        "release": local_release.or(hub_release),
        "latest_update": hub_release,
        "hub_url": hub_url,
        "machine": machine,
        "review_count": review_count,
        "hub_review_count": hub_review_count,
        "problems": local_problems,
        "contact_error": contact_error,
        "hub_reachable": hub_reachable,
        "artifacts_enabled": artifacts_enabled,
        "subagents_enabled": subagents_enabled,
        "counts": counts,
        "agents": agents,
    })
}

async fn get_status(State(state): State<Arc<OverlayState>>) -> Response {
    Json(build_status(&state).await).into_response()
}

fn local_notice_guidance(problem: &str) -> (&'static str, String) {
    let lower = problem.to_ascii_lowercase();
    if lower.contains("mcp server")
        && (lower.contains("missing")
            || lower.contains("isn't set up")
            || lower.contains("not found"))
    {
        (
            "/mcp",
            "Install the required command or path on this machine, or open MCP in the hub to restrict this server to the machine where it lives.".to_owned(),
        )
    } else if lower.contains("mcp") {
        (
            "/mcp",
            "Check this machine's MCP configuration or open MCP in the hub to review server settings.".to_owned(),
        )
    } else if lower.contains("hook") {
        (
            "/hooks",
            "Check the hook script on this machine, or open Hooks in the hub to limit it to machines that have it.".to_owned(),
        )
    } else if lower.contains("skill") {
        (
            "/skills",
            "Check the skill folder on this machine, or review it on the hub's Skills page."
                .to_owned(),
        )
    } else {
        (
            "/",
            "Run `mxtp status` on this machine for details, or open the hub to review.".to_owned(),
        )
    }
}

fn local_notice_item(problem: &str, machine: &str) -> Value {
    let (hub_path, how) = local_notice_guidance(problem);
    let mut obj = json!({
        "id": Value::Null,
        "kind": "local-notice",
        "title": problem,
        "fix": "on_machine",
        "how": how,
        "hub_path": hub_path,
        "source": "local",
    });
    if !machine.is_empty() {
        obj["machine"] = Value::String(machine.to_owned());
    }
    obj
}

async fn get_review(State(state): State<Arc<OverlayState>>) -> Response {
    let config = Config::load(&state.paths.config).ok();
    let machine = config
        .as_ref()
        .map_or_else(String::new, |c| c.machine.clone());
    let hub_url = resolve_hub_origin(&state).unwrap_or_default();
    let local_problems = actionable_local_problems(&state.paths.last_update);

    match call_mcp_tool(
        &state,
        "list_review_items",
        json!({}),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(hub_val) => {
            let mut items: Vec<Value> = hub_val
                .get("items")
                .and_then(Value::as_array)
                .cloned()
                .unwrap_or_default();
            let seen_titles: BTreeSet<String> = items
                .iter()
                .filter_map(|it| it.get("title").and_then(Value::as_str))
                .map(|t| t.trim().to_ascii_lowercase())
                .collect();
            for problem in &local_problems {
                let key = problem.trim().to_ascii_lowercase();
                if !key.is_empty() && !seen_titles.contains(&key) {
                    items.push(local_notice_item(problem, &machine));
                }
            }
            let can_bring_in = items
                .iter()
                .filter(|v| v.get("fix").and_then(Value::as_str) == Some("bring_in"))
                .count();
            Json(json!({
                "hub": hub_val.get("hub").cloned().unwrap_or(Value::Null),
                "hub_url": hub_url,
                "hub_reachable": true,
                "count": items.len(),
                "can_bring_in": can_bring_in,
                "items": items,
                "local_problems": local_problems,
                "next_step": hub_val.get("next_step").cloned().unwrap_or(Value::Null),
            }))
            .into_response()
        }
        Err(err) if !local_problems.is_empty() => {
            let hub_error = match err {
                GatewayError::Unconfigured(m)
                | GatewayError::Unreachable(m)
                | GatewayError::Tool { message: m, .. } => m,
            };
            let items: Vec<Value> = local_problems
                .iter()
                .map(|p| local_notice_item(p, &machine))
                .collect();
            Json(json!({
                "hub": Value::Null,
                "hub_url": hub_url,
                "hub_reachable": false,
                "hub_error": hub_error,
                "count": items.len(),
                "can_bring_in": 0,
                "items": items,
                "local_problems": local_problems,
                "next_step": Value::Null,
            }))
            .into_response()
        }
        Err(err) => err.into_response(),
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct BringInBody {
    #[serde(default)]
    ids: Vec<String>,
    #[serde(default)]
    all: bool,
}

fn validate_review_id(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.len() > 256
        || trimmed.contains('\\')
        || trimmed.contains("..")
        || trimmed.chars().any(char::is_control)
        || !trimmed.contains(':')
    {
        return Err("Invalid review item id.".to_owned());
    }
    Ok(trimmed.to_owned())
}

async fn review_bring_in(
    State(state): State<Arc<OverlayState>>,
    Json(body): Json<BringInBody>,
) -> Response {
    if !body.all && body.ids.is_empty() {
        return json_error(
            StatusCode::BAD_REQUEST,
            "Pass at least one item id, or set all: true.",
        );
    }
    if body.ids.len() > 200 {
        return json_error(StatusCode::BAD_REQUEST, "At most 200 ids at once.");
    }
    let args = if body.all {
        json!({ "all": true })
    } else {
        let mut cleaned = Vec::with_capacity(body.ids.len());
        for raw in &body.ids {
            match validate_review_id(raw) {
                Ok(id) => cleaned.push(id),
                Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
            }
        }
        json!({ "ids": cleaned })
    };
    match call_mcp_tool(&state, "bring_in", args, Duration::from_secs(30)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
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
    AxumPath((scope, name)): AxumPath<(String, String)>,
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
    AxumPath((scope, name)): AxumPath<(String, String)>,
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
    AxumPath((scope, name)): AxumPath<(String, String)>,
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

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ImportGithubBody {
    repo: String,
    #[serde(default)]
    git_ref: Option<String>,
    #[serde(default)]
    names: Option<Vec<String>>,
    #[serde(default)]
    target: Option<String>,
}

fn validate_github_repo(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.len() > 512
        || trimmed.contains('\\')
        || trimmed.contains("..")
        || trimmed.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return Err(
            "Enter a GitHub repository like owner/repo or https://github.com/owner/repo."
                .to_owned(),
        );
    }
    if trimmed.contains("://") {
        let Some(rest) = trimmed.strip_prefix("https://github.com/") else {
            return Err(
                "Only public https://github.com/ URLs or owner/repo slugs are supported."
                    .to_owned(),
            );
        };
        let parts: Vec<&str> = rest.trim_end_matches('/').split('/').collect();
        if parts.len() < 2
            || parts
                .iter()
                .any(|p| p.is_empty() || *p == "." || *p == "..")
        {
            return Err(
                "Enter a GitHub repository URL like https://github.com/owner/repo.".to_owned(),
            );
        }
    } else {
        let parts: Vec<&str> = trimmed.split('/').collect();
        if parts.len() < 2
            || parts
                .iter()
                .any(|p| p.is_empty() || *p == "." || *p == "..")
        {
            return Err(
                "Enter a repository as owner/repo or a https://github.com/ URL.".to_owned(),
            );
        }
    }
    Ok(trimmed.to_owned())
}

fn validate_git_ref(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    if trimmed.is_empty()
        || trimmed.len() > 256
        || trimmed.contains('\\')
        || trimmed.contains("..")
        || trimmed.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return Err("Invalid git ref.".to_owned());
    }
    Ok(trimmed.to_owned())
}

async fn import_skill_from_github(
    State(state): State<Arc<OverlayState>>,
    Json(body): Json<ImportGithubBody>,
) -> Response {
    let repo = match validate_github_repo(&body.repo) {
        Ok(r) => r,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
    };
    let mut map = serde_json::Map::new();
    map.insert("repo".to_owned(), Value::String(repo));

    if let Some(git_ref) = body
        .git_ref
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        match validate_git_ref(git_ref) {
            Ok(clean) => {
                map.insert("git_ref".to_owned(), Value::String(clean));
            }
            Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
        }
    }
    if let Some(target) = body
        .target
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        if let Err(msg) = validate_segment(target, "target scope") {
            return json_error(StatusCode::BAD_REQUEST, msg);
        }
        map.insert("target".to_owned(), Value::String(target.to_owned()));
    }
    if let Some(names) = body.names {
        if names.len() > 100 {
            return json_error(StatusCode::BAD_REQUEST, "At most 100 skill names at once.");
        }
        let mut cleaned = Vec::with_capacity(names.len());
        for n in names {
            let trimmed = n.trim();
            if trimmed.is_empty() {
                continue;
            }
            if let Err(msg) = validate_segment(trimmed, "skill name") {
                return json_error(StatusCode::BAD_REQUEST, msg);
            }
            cleaned.push(Value::String(trimmed.to_owned()));
        }
        if !cleaned.is_empty() {
            map.insert("names".to_owned(), Value::Array(cleaned));
        }
    }

    match call_mcp_tool(
        &state,
        "add_skill_from_github",
        Value::Object(map),
        Duration::from_secs(45),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

fn validate_agent_id(raw: &str) -> Result<String, String> {
    let trimmed = raw.trim();
    match trimmed.parse::<HarnessKind>().ok().filter(|k| !k.is_host()) {
        Some(k) => Ok(k.id().to_owned()),
        None => Err(format!("Unknown agent {trimmed:?}.")),
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SkillAgentsBody {
    on: bool,
    #[serde(default)]
    agent: Option<String>,
}

async fn set_skill_agents(
    State(state): State<Arc<OverlayState>>,
    AxumPath((scope, name)): AxumPath<(String, String)>,
    Json(body): Json<SkillAgentsBody>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "skill name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let mut args = json!({
        "scope": scope,
        "name": name,
        "on": body.on,
    });
    if let Some(agent_raw) = body
        .agent
        .as_deref()
        .map(str::trim)
        .filter(|a| !a.is_empty() && !a.eq_ignore_ascii_case("all"))
    {
        match validate_agent_id(agent_raw) {
            Ok(id) => args["agent"] = Value::String(id),
            Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
        }
    }
    match call_mcp_tool(&state, "set_skill_agents", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

#[derive(Default)]
enum OnlyProjectsField {
    #[default]
    Omitted,
    Clear,
    Set(Vec<String>),
}

impl<'de> Deserialize<'de> for OnlyProjectsField {
    fn deserialize<D>(d: D) -> Result<Self, D::Error>
    where
        D: serde::Deserializer<'de>,
    {
        Ok(match Option::<Vec<String>>::deserialize(d)? {
            None => Self::Clear,
            Some(list) => Self::Set(list),
        })
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SkillPlacementBody {
    #[serde(default)]
    agents_off: Option<Vec<String>>,
    #[serde(default)]
    only_projects: OnlyProjectsField,
}

async fn set_skill_placement(
    State(state): State<Arc<OverlayState>>,
    AxumPath((scope, name)): AxumPath<(String, String)>,
    Json(body): Json<SkillPlacementBody>,
) -> Response {
    if let Err(msg) =
        validate_segment(&scope, "scope").and_then(|()| validate_segment(&name, "skill name"))
    {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    if body.agents_off.is_none() && matches!(body.only_projects, OnlyProjectsField::Omitted) {
        return json_error(
            StatusCode::BAD_REQUEST,
            "Specify agents_off, only_projects, or both.",
        );
    }
    let mut map = serde_json::Map::new();
    map.insert("scope".to_owned(), Value::String(scope));
    map.insert("name".to_owned(), Value::String(name));

    if let Some(off) = body.agents_off {
        if off.len() > 64 {
            return json_error(StatusCode::BAD_REQUEST, "Too many agents in agents_off.");
        }
        let mut cleaned = Vec::with_capacity(off.len());
        for raw in off {
            match validate_agent_id(&raw) {
                Ok(id) => cleaned.push(Value::String(id)),
                Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
            }
        }
        map.insert("agents_off".to_owned(), Value::Array(cleaned));
    }

    match body.only_projects {
        OnlyProjectsField::Omitted => {}
        OnlyProjectsField::Clear => {
            map.insert("only_projects".to_owned(), Value::Null);
        }
        OnlyProjectsField::Set(projects) => {
            if projects.len() > 200 {
                return json_error(
                    StatusCode::BAD_REQUEST,
                    "Too many projects in only_projects.",
                );
            }
            let mut cleaned = Vec::with_capacity(projects.len());
            for raw in projects {
                let trimmed = raw.trim();
                if let Err(msg) = validate_segment(trimmed, "project name") {
                    return json_error(StatusCode::BAD_REQUEST, msg);
                }
                cleaned.push(Value::String(trimmed.to_owned()));
            }
            map.insert("only_projects".to_owned(), Value::Array(cleaned));
        }
    }

    match call_mcp_tool(
        &state,
        "set_skill_placement",
        Value::Object(map),
        Duration::from_secs(20),
    )
    .await
    {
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

async fn read_memory(
    State(state): State<Arc<OverlayState>>,
    AxumPath(name): AxumPath<String>,
) -> Response {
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
    AxumPath(name): AxumPath<String>,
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
    AxumPath((scope, file)): AxumPath<(String, String)>,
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
    AxumPath((scope, file)): AxumPath<(String, String)>,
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
    AxumPath((scope, name)): AxumPath<(String, String)>,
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

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct SecretLinkBody {
    #[serde(default)]
    key_name: Option<String>,
    #[serde(default)]
    oauth_server: Option<String>,
    #[serde(default)]
    note: Option<String>,
}

async fn request_mcp_secret_link(
    State(state): State<Arc<OverlayState>>,
    Json(body): Json<SecretLinkBody>,
) -> Response {
    let key_name = body
        .key_name
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty());
    let oauth_server = body
        .oauth_server
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty());

    let mut args = serde_json::Map::new();
    match (key_name, oauth_server) {
        (Some(k), None) => {
            if !mixtape_core::catalog::mcp_gateway::valid_key_name(k) {
                return json_error(
                    StatusCode::BAD_REQUEST,
                    "Invalid key_name (lowercase letters, digits, '.', '-', '_').",
                );
            }
            args.insert("key_name".to_owned(), Value::String(k.to_owned()));
        }
        (None, Some(sv)) => {
            if let Err(msg) = validate_segment(sv, "oauth_server") {
                return json_error(StatusCode::BAD_REQUEST, msg);
            }
            args.insert("oauth_server".to_owned(), Value::String(sv.to_owned()));
        }
        _ => {
            return json_error(
                StatusCode::BAD_REQUEST,
                "Pass exactly one of key_name or oauth_server.",
            );
        }
    }

    if let Some(note) = body
        .note
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        if note.len() > 256 || note.chars().any(char::is_control) {
            return json_error(StatusCode::BAD_REQUEST, "Invalid note.");
        }
        args.insert("note".to_owned(), Value::String(note.to_owned()));
    }

    match call_mcp_tool(
        &state,
        "request_secret_link",
        Value::Object(args),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

fn is_feature_disabled_err(err: &GatewayError, feature_phrase: &str) -> bool {
    match err {
        GatewayError::Tool { status, message } => {
            let lower = message.to_ascii_lowercase();
            *status == StatusCode::BAD_REQUEST
                || lower.contains(feature_phrase)
                || lower.contains("unknown tool")
        }
        GatewayError::Unconfigured(_) | GatewayError::Unreachable(_) => false,
    }
}

async fn list_artifacts(State(state): State<Arc<OverlayState>>) -> Response {
    match call_mcp_tool(&state, "list_artifacts", json!({}), Duration::from_secs(20)).await {
        Ok(mut v) => {
            if let Some(obj) = v.as_object_mut() {
                obj.insert("enabled".to_owned(), Value::Bool(true));
                if let Some(hub) = resolve_hub_origin(&state) {
                    obj.insert(
                        "hub_url".to_owned(),
                        Value::String(format!("{hub}/artifacts")),
                    );
                }
            }
            Json(v).into_response()
        }
        Err(ref e)
            if is_feature_disabled_err(e, "artifacts is off")
                || is_feature_disabled_err(e, "artifacts off") =>
        {
            Json(json!({ "enabled": false, "artifacts": [] })).into_response()
        }
        Err(e) => e.into_response(),
    }
}

#[derive(Deserialize, Default)]
struct ArtifactReadQuery {
    version: Option<u32>,
}

async fn read_artifact(
    State(state): State<Arc<OverlayState>>,
    AxumPath(slug): AxumPath<String>,
    Query(q): Query<ArtifactReadQuery>,
) -> Response {
    if let Err(msg) = validate_segment(&slug, "artifact slug") {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let mut args = json!({ "slug": slug });
    if let Some(v) = q.version {
        if v == 0 {
            return json_error(StatusCode::BAD_REQUEST, "Version must be >= 1.");
        }
        args["version"] = json!(v);
    }
    let mut detail =
        match call_mcp_tool(&state, "read_artifact", args, Duration::from_secs(20)).await {
            Ok(v) => v,
            Err(e) => return e.into_response(),
        };
    let comments_val = call_mcp_tool(
        &state,
        "list_artifact_comments",
        json!({ "slug": slug }),
        Duration::from_secs(20),
    )
    .await
    .ok();
    let comments = comments_val
        .as_ref()
        .and_then(|c| c.get("comments"))
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    let unresolved = comments
        .iter()
        .filter(|c| !c.get("resolved").and_then(Value::as_bool).unwrap_or(false))
        .count();
    if let Some(obj) = detail.as_object_mut() {
        obj.insert("comments".to_owned(), Value::Array(comments));
        obj.insert("unresolved_comments".to_owned(), json!(unresolved));
        if let Some(hub) = resolve_hub_origin(&state) {
            obj.insert(
                "hub_url".to_owned(),
                Value::String(format!("{hub}/artifacts/{slug}")),
            );
        }
    }
    Json(detail).into_response()
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PromoteArtifactBody {
    version: u64,
}

async fn promote_artifact(
    State(state): State<Arc<OverlayState>>,
    AxumPath(slug): AxumPath<String>,
    Json(body): Json<PromoteArtifactBody>,
) -> Response {
    if let Err(msg) = validate_segment(&slug, "artifact slug") {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    let Ok(version) = u32::try_from(body.version) else {
        return json_error(StatusCode::BAD_REQUEST, "Invalid artifact version.");
    };
    if version == 0 {
        return json_error(StatusCode::BAD_REQUEST, "Version must be >= 1.");
    }
    let args = json!({ "slug": slug, "version": version });
    match call_mcp_tool(&state, "promote_artifact", args, Duration::from_secs(20)).await {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn list_subagents(State(state): State<Arc<OverlayState>>) -> Response {
    match call_mcp_tool(&state, "list_subagents", json!({}), Duration::from_secs(20)).await {
        Ok(mut v) => {
            if let Some(obj) = v.as_object_mut() {
                obj.insert("enabled".to_owned(), Value::Bool(true));
                if let Some(hub) = resolve_hub_origin(&state) {
                    obj.insert(
                        "hub_url".to_owned(),
                        Value::String(format!("{hub}/subagents")),
                    );
                }
            }
            Json(v).into_response()
        }
        Err(ref e)
            if is_feature_disabled_err(e, "subagents is off")
                || is_feature_disabled_err(e, "subagents off") =>
        {
            Json(json!({ "enabled": false, "subagents": [] })).into_response()
        }
        Err(e) => e.into_response(),
    }
}

async fn read_subagent(
    State(state): State<Arc<OverlayState>>,
    AxumPath(name): AxumPath<String>,
) -> Response {
    if let Err(msg) = validate_segment(&name, "subagent name") {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    match call_mcp_tool(
        &state,
        "read_subagent",
        json!({ "name": name }),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn upsert_subagent(
    State(state): State<Arc<OverlayState>>,
    AxumPath(name): AxumPath<String>,
    Json(body): Json<ContentBody>,
) -> Response {
    if let Err(msg) = validate_segment(&name, "subagent name") {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    match call_mcp_tool(
        &state,
        "upsert_subagent",
        json!({ "name": name, "content": body.content }),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
        Err(e) => e.into_response(),
    }
}

async fn delete_subagent(
    State(state): State<Arc<OverlayState>>,
    AxumPath(name): AxumPath<String>,
) -> Response {
    if let Err(msg) = validate_segment(&name, "subagent name") {
        return json_error(StatusCode::BAD_REQUEST, msg);
    }
    match call_mcp_tool(
        &state,
        "delete_subagent",
        json!({ "name": name }),
        Duration::from_secs(20),
    )
    .await
    {
        Ok(v) => Json(v).into_response(),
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

#[derive(Deserialize, Default)]
#[serde(deny_unknown_fields)]
struct OpenHubBody {
    #[serde(default)]
    path: Option<String>,
    /// When true, if Mixtape Desktop is not already listening on its control socket,
    /// fall back directly to opening the exact URL in the browser rather than cold-launching
    /// Desktop to `/` (which would drop path-critical URLs like `/mcp/connect/<id>`).
    #[serde(default)]
    prefer_browser_if_cold: bool,
}

/// Validates a contextual hub path for `/open-hub`.
///
/// Accepts empty/`None` or a relative `/...` path without whitespace, `#`, `//`, `\`,
/// `..`/`.` segments, scheme markers, control chars, or encoded traversal/separator/newline sequences.
/// Returns `(optional_socket_path, url_suffix)` where `optional_socket_path` is `Some` only when
/// the path portion strictly matches `[A-Za-z0-9/_-]+` (matching Desktop's control-socket allowlist).
fn validate_hub_path(raw: Option<&str>) -> Result<(Option<String>, String), String> {
    let Some(raw) = raw else {
        return Ok((Some("/".to_owned()), String::new()));
    };
    if raw.is_empty() {
        return Ok((Some("/".to_owned()), String::new()));
    }
    if raw.len() > 512
        || !raw.starts_with('/')
        || raw.starts_with("//")
        || raw.contains('\\')
        || raw.contains('#')
        || raw.contains("://")
        || raw.chars().any(|c| c.is_control() || c.is_whitespace())
    {
        return Err("Invalid hub path.".to_owned());
    }
    let lower = raw.to_ascii_lowercase();
    for bad in ["%00", "%0a", "%0d", "%2e", "%2f", "%5c", "%25"] {
        if lower.contains(bad) {
            return Err("Invalid hub path.".to_owned());
        }
    }
    let path_only = raw.split('?').next().unwrap_or(raw);
    if path_only.contains("//") || path_only.split('/').any(|seg| seg == "." || seg == "..") {
        return Err("Invalid hub path.".to_owned());
    }
    // Only send paths matching Desktop's strict `[A-Za-z0-9/_-]+` allowlist over the Unix
    // control socket, and never send query strings over the socket.
    let socket_path = (!raw.contains('?')
        && path_only
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'/' | b'_' | b'-')))
    .then(|| path_only.to_owned());
    Ok((socket_path, raw.to_owned()))
}

#[cfg(unix)]
fn current_euid(home: &Path) -> Option<u32> {
    use std::os::unix::fs::MetadataExt as _;
    #[cfg(target_os = "linux")]
    if let Ok(meta) = std::fs::metadata("/proc/self") {
        return Some(meta.uid());
    }
    std::fs::metadata(home).ok().map(|m| m.uid())
}

#[cfg(unix)]
fn try_focus_desktop_socket(candidates: &[PathBuf], socket_path: &str, euid: u32) -> bool {
    use std::io::Write as _;
    use std::os::unix::fs::{FileTypeExt as _, MetadataExt as _, PermissionsExt as _};
    use std::os::unix::net::UnixStream;

    for candidate in candidates {
        let Some(parent) = candidate.parent() else {
            continue;
        };
        let Ok(parent_meta) = std::fs::symlink_metadata(parent) else {
            continue;
        };
        if parent_meta.file_type().is_symlink()
            || !parent_meta.is_dir()
            || parent_meta.uid() != euid
            || (parent_meta.permissions().mode() & 0o022) != 0
        {
            continue;
        }
        let Ok(meta) = std::fs::symlink_metadata(candidate) else {
            continue;
        };
        if meta.file_type().is_symlink() || !meta.file_type().is_socket() || meta.uid() != euid {
            continue;
        }
        if let Ok(mut stream) = UnixStream::connect(candidate) {
            let _ = stream.set_write_timeout(Some(Duration::from_millis(500)));
            let _ = stream.set_read_timeout(Some(Duration::from_millis(200)));
            let payload = format!("open {socket_path}\n");
            if stream.write_all(payload.as_bytes()).is_ok() && stream.flush().is_ok() {
                return true;
            }
        }
    }
    false
}

#[cfg(not(unix))]
fn try_focus_desktop_socket(_candidates: &[PathBuf], _socket_path: &str, _euid: u32) -> bool {
    false
}

fn spawn_reaped(mut cmd: Command) -> bool {
    let Ok(mut child) = cmd
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
    else {
        return false;
    };
    let _ = std::thread::Builder::new()
        .name("desktop-reaper".into())
        .spawn(move || {
            let _ = child.wait();
        });
    true
}

#[cfg(all(unix, not(target_os = "macos")))]
fn is_executable_file(path: &Path) -> bool {
    use std::os::unix::fs::PermissionsExt as _;
    std::fs::metadata(path).is_ok_and(|m| m.is_file() && (m.permissions().mode() & 0o111 != 0))
}

#[cfg(not(unix))]
fn is_executable_file(path: &Path) -> bool {
    std::fs::metadata(path).is_ok_and(|m| m.is_file())
}

fn default_desktop_open_config(home: &Path) -> DesktopOpenConfig {
    let mut socket_candidates = Vec::new();
    if let Some(runtime) = std::env::var_os("XDG_RUNTIME_DIR").filter(|v| !v.is_empty()) {
        socket_candidates.push(PathBuf::from(runtime).join("mixtape-desktop.sock"));
    }
    if let Some(state_home) = std::env::var_os("XDG_STATE_HOME").filter(|v| !v.is_empty()) {
        socket_candidates.push(
            PathBuf::from(state_home)
                .join("mixtape-desktop")
                .join("control.sock"),
        );
    }
    socket_candidates.push(
        home.join(".local")
            .join("state")
            .join("mixtape-desktop")
            .join("control.sock"),
    );

    #[cfg(target_os = "macos")]
    let binary_candidates = vec![
        home.join("Applications").join("Mixtape.app"),
        PathBuf::from("/Applications/Mixtape.app"),
    ];

    #[cfg(not(target_os = "macos"))]
    let (binary_candidates, search_path) = (
        vec![
            home.join(".local").join("bin").join("mixtape-desktop"),
            PathBuf::from("/usr/local/bin/mixtape-desktop"),
            PathBuf::from("/usr/bin/mixtape-desktop"),
        ],
        true,
    );

    DesktopOpenConfig {
        socket_candidates,
        binary_candidates,
        #[cfg(not(target_os = "macos"))]
        search_path,
    }
}

#[cfg(not(target_os = "macos"))]
fn find_desktop_binary(cfg: &DesktopOpenConfig) -> Option<PathBuf> {
    for candidate in &cfg.binary_candidates {
        if is_executable_file(candidate) {
            return Some(candidate.clone());
        }
    }
    if cfg.search_path
        && let Some(path_var) = std::env::var_os("PATH")
    {
        for dir in std::env::split_paths(&path_var) {
            let candidate = dir.join("mixtape-desktop");
            if is_executable_file(&candidate) {
                return Some(candidate);
            }
        }
    }
    None
}

fn try_open_desktop(
    cfg: &DesktopOpenConfig,
    socket_path: Option<&str>,
    home: &Path,
    prefer_browser_if_cold: bool,
) -> Option<&'static str> {
    #[cfg(unix)]
    if let (Some(path), Some(euid)) = (socket_path, current_euid(home))
        && try_focus_desktop_socket(&cfg.socket_candidates, path, euid)
    {
        return Some("focus");
    }
    #[cfg(not(unix))]
    let _ = (socket_path, home);

    if prefer_browser_if_cold {
        return None;
    }

    #[cfg(target_os = "macos")]
    {
        for app in &cfg.binary_candidates {
            if app.is_dir() {
                let mut cmd = Command::new("/usr/bin/open");
                cmd.arg("-a").arg(app);
                if spawn_reaped(cmd) {
                    return Some("launch");
                }
            }
        }
    }

    #[cfg(not(target_os = "macos"))]
    {
        if let Some(bin) = find_desktop_binary(cfg)
            && spawn_reaped(Command::new(&bin))
        {
            return Some("launch");
        }
    }

    None
}

async fn open_hub(
    State(state): State<Arc<OverlayState>>,
    body: Option<Json<OpenHubBody>>,
) -> Response {
    let body = body.map_or_default(|Json(b)| b);
    let (socket_path, url_suffix) = match validate_hub_path(body.path.as_deref()) {
        Ok(v) => v,
        Err(msg) => return json_error(StatusCode::BAD_REQUEST, msg),
    };

    let web_url = resolve_hub_origin(&state)
        .filter(|u| !u.is_empty())
        .map(|hub| format!("{hub}{url_suffix}"));

    let cfg = state
        .desktop_open_override
        .clone()
        .unwrap_or_else(|| default_desktop_open_config(&state.paths.home));
    let home = state.paths.home.clone();
    let prefer_browser = body.prefer_browser_if_cold;
    let desktop_method = tokio::task::spawn_blocking(move || {
        try_open_desktop(&cfg, socket_path.as_deref(), &home, prefer_browser)
    })
    .await
    .ok()
    .flatten();

    if let Some(method) = desktop_method {
        let mut out = json!({
            "opened": "desktop",
            "method": method,
        });
        if let Some(url) = web_url {
            out["url"] = Value::String(url);
        }
        return Json(out).into_response();
    }

    let Some(url) = web_url else {
        return json_error(
            StatusCode::SERVICE_UNAVAILABLE,
            "Mixtape hub URL is not configured on this machine.",
        );
    };
    Json(json!({
        "opened": "web",
        "url": url,
    }))
    .into_response()
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::config::Paths;
    use crate::last::LastUpdate;
    use crate::t3_overlay::{OverlayIdentity, UpstreamOrigin};
    use axum::body::to_bytes;

    async fn spawn_mock_gateway(review_items: Vec<Value>) -> (u16, tokio::task::JoinHandle<()>) {
        let items = Arc::new(review_items);
        let router = Router::new().route(
            "/gateway/mixtape",
            post(move |Json(req): Json<Value>| {
                let items = Arc::clone(&items);
                async move {
                    let id = req.get("id").cloned().unwrap_or_else(|| json!(1));
                    let name = req
                        .pointer("/params/name")
                        .and_then(Value::as_str)
                        .unwrap_or_default();
                    let payload = match name {
                        "mixtape_status" => json!({
                            "latest_update": 12,
                            "counts": {
                                "skills": { "total": 1 },
                                "instructions": 1,
                                "memory": 0,
                                "hooks": 0,
                                "subagents": 0,
                                "mcp_servers": { "total": 1 },
                                "pending_review_items": { "total": items.len() }
                            }
                        }),
                        "list_review_items" => json!({
                            "hub": "hub",
                            "count": items.len(),
                            "items": *items,
                            "next_step": Value::Null,
                        }),
                        _ => json!({}),
                    };
                    Json(json!({
                        "jsonrpc": "2.0",
                        "id": id,
                        "result": {
                            "content": [{ "type": "text", "text": payload.to_string() }],
                            "isError": false
                        }
                    }))
                }
            }),
        );
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let handle = tokio::spawn(async move {
            let _ = axum::serve(listener, router).await;
        });
        (port, handle)
    }

    fn make_state(tmp: &Path, gw_port: u16, problems: Vec<&str>) -> Arc<OverlayState> {
        let paths = Paths::new(tmp);
        LastUpdate {
            number: 12,
            at: 1_700_000_000,
            summary: vec![],
            lines: vec![],
            problems: problems.into_iter().map(str::to_owned).collect(),
        }
        .save(&paths.last_update)
        .unwrap();
        let identity = OverlayIdentity::load_or_create(&paths.t3_overlay_key).unwrap();
        let mut state = OverlayState::with_parts(
            paths,
            identity,
            UpstreamOrigin::fixed("http://127.0.0.1:1", 47391),
            47391,
        )
        .unwrap();
        state.gateway_override = Some((
            format!("http://127.0.0.1:{gw_port}"),
            Zeroizing::new("atg_test_token".to_owned()),
        ));
        state.disable_local_sync = true;
        Arc::new(state)
    }

    #[tokio::test]
    async fn benign_requires_skips_stay_synced_and_absent_from_review() {
        let (gw_port, _gw) = spawn_mock_gateway(Vec::new()).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = make_state(
            tmp.path(),
            gw_port,
            vec![
                "MCP server cua-driver isn't set up on this machine: a path it requires is missing",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
            ],
        );

        let status = build_status(&state).await;
        assert_eq!(status["state"], "synced", "{status}");
        assert_eq!(status["review_count"], 0, "{status}");
        assert_eq!(status["problems"], json!([]), "{status}");

        let review_resp = get_review(State(Arc::clone(&state))).await;
        let body = to_bytes(review_resp.into_body(), 1024 * 1024)
            .await
            .unwrap();
        let review: Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(review["count"], 0, "{review}");
        assert_eq!(review["items"], json!([]), "{review}");
        assert_eq!(review["local_problems"], json!([]), "{review}");
    }

    #[tokio::test]
    async fn pinned_mcp_missing_requires_and_real_faults_still_trigger_needs_attention() {
        let (gw_port, _gw) = spawn_mock_gateway(Vec::new()).await;
        let tmp = tempfile::tempdir().unwrap();
        let state = make_state(
            tmp.path(),
            gw_port,
            vec![
                "MCP server optional-tool isn't set up on this machine: a path it requires is missing",
                "skill apple-release skipped here: requires xcodebuild (not installed)",
                "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
                "can't write ~/.codex/config.toml: permission denied",
            ],
        );

        let status = build_status(&state).await;
        assert_eq!(status["state"], "needs_attention", "{status}");
        assert_eq!(status["review_count"], 2, "{status}");
        assert_eq!(
            status["problems"],
            json!([
                "MCP server cua-driver is pinned to this machine, but a path it requires is missing",
                "can't write ~/.codex/config.toml: permission denied"
            ])
        );

        let review_resp = get_review(State(Arc::clone(&state))).await;
        let body = to_bytes(review_resp.into_body(), 1024 * 1024)
            .await
            .unwrap();
        let review: Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(review["count"], 2, "{review}");
        let items = review["items"].as_array().unwrap();
        assert!(items.iter().any(|it| {
            it["kind"] == "local-notice"
                && it["hub_path"] == "/mcp"
                && it["title"]
                    == "MCP server cua-driver is pinned to this machine, but a path it requires is missing"
        }));
        assert!(items.iter().any(|it| {
            it["kind"] == "local-notice"
                && it["title"] == "can't write ~/.codex/config.toml: permission denied"
        }));
    }
}
