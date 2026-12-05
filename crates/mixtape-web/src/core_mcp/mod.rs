//! Built-in Core Mixtape MCP Server (`/gateway/mixtape`).
//!
//! Speaks MCP Streamable HTTP (JSON-RPC 2.0 over POST) authenticated strictly with each
//! paired machine's gateway token (`Authorization: Bearer atg_…`). Every `tools/call` is
//! logged to the gateway use log (machine, server `"mixtape"`, tool, verdict — never
//! arguments or results).
//!
//! Write tools commit atomically to git with the `Mixtape-Change: mcp` trailer and never
//! sign or store a `VerifiedRelease`: changes reach machines only after the owner reviews
//! and taps their passkey on the hub.

pub(crate) mod read;
mod schema;
pub(crate) mod write;

use axum::body::Bytes;
use axum::http::{HeaderMap, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_core::catalog::mcp::BUILTIN_SERVER;
use mixtape_gateway::{Gateway, log, rpc, tokens};
use serde_json::{Value, json};

use crate::AppState;

/// Default MCP protocol version when the client doesn't specify one.
const DEFAULT_PROTOCOL_VERSION: &str = "2025-03-26";

pub(crate) enum ToolOutcome {
    Ok(Value),
    Err {
        /// Short static/safe verdict reason recorded in the gateway use log (never arguments!).
        audit_reason: &'static str,
        message: String,
    },
    Unknown,
}

impl ToolOutcome {
    pub(crate) const fn ok(value: Value) -> Self {
        Self::Ok(value)
    }

    pub(crate) fn err(audit_reason: &'static str, message: impl Into<String>) -> Self {
        Self::Err {
            audit_reason,
            message: message.into(),
        }
    }
}

fn plain(status: StatusCode, text: &'static str) -> Response {
    (status, text).into_response()
}

fn json_resp(status: StatusCode, v: &Value) -> Response {
    (
        status,
        [(header::CONTENT_TYPE, "application/json")],
        serde_json::to_vec(v).unwrap_or_default(),
    )
        .into_response()
}

fn bearer(headers: &HeaderMap) -> Option<&str> {
    headers
        .get(header::AUTHORIZATION)?
        .to_str()
        .ok()?
        .strip_prefix("Bearer ")
        .map(str::trim)
}

fn note(gw: &Gateway, machine: &str, tool: &str, refused: Option<&str>) {
    gw.log.record(log::Entry {
        at: tokens::now(),
        machine: log::clean(machine, 64),
        server: BUILTIN_SERVER.to_owned(),
        tool: log::clean(tool, 128),
        allowed: refused.is_none(),
        reason: refused.unwrap_or_default().to_owned(),
        times: 1,
    });
}

/// Handles one Streamable HTTP request to `/gateway/mixtape`.
pub(crate) async fn handle(
    s: &AppState,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let Some(gw) = &s.gateway else {
        return StatusCode::NOT_FOUND.into_response();
    };
    let Some(token) = bearer(&headers) else {
        return plain(
            StatusCode::UNAUTHORIZED,
            "Send this machine's Mixtape gateway token as a Bearer token.\n",
        );
    };
    let Some(who) = gw.tokens.authenticate(token) else {
        note(gw, "unknown", "", Some("unknown or revoked token"));
        return plain(
            StatusCode::UNAUTHORIZED,
            "That gateway token is unknown or was revoked.\n",
        );
    };

    if method == Method::GET && body.is_empty() {
        return (
            StatusCode::METHOD_NOT_ALLOWED,
            [(header::ALLOW, "POST, DELETE")],
            "This server sends nothing unasked; POST JSON-RPC requests.\n",
        )
            .into_response();
    }
    if method == Method::DELETE && body.is_empty() {
        return StatusCode::NO_CONTENT.into_response();
    }
    if method != Method::POST {
        note(gw, &who.machine, "", Some("method not allowed"));
        return (
            StatusCode::METHOD_NOT_ALLOWED,
            [(header::ALLOW, "POST, DELETE")],
            "Send POST with a JSON-RPC message, or DELETE without a body.\n",
        )
            .into_response();
    }

    let message = match rpc::read(&body) {
        Ok(m) => m,
        Err(why) => return plain(StatusCode::BAD_REQUEST, why),
    };
    if !rpc::headers_agree(&headers, &message) {
        note(
            gw,
            &who.machine,
            message.tool.as_deref().unwrap_or(""),
            Some("headers disagree with the body"),
        );
        return plain(
            StatusCode::BAD_REQUEST,
            "Mcp-Method or Mcp-Name doesn't match the message.\n",
        );
    }

    // Notifications (e.g. `notifications/initialized`) carry no id and get 202 Accepted.
    if !message.is_request() {
        return StatusCode::ACCEPTED.into_response();
    }

    let answer = handle_request(s, gw, &who.machine, &message, &message.parsed).await;
    json_resp(StatusCode::OK, &answer)
}

async fn handle_request(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    message: &rpc::Message,
    raw: &Value,
) -> Value {
    let id = message.id.as_ref();
    let params = raw.get("params");

    match message.method.as_deref() {
        Some("initialize") => {
            let requested = params
                .and_then(|p| p.get("protocolVersion"))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|v| !v.is_empty() && v.len() <= 32 && v.is_ascii());
            let protocol_version = requested.unwrap_or(DEFAULT_PROTOCOL_VERSION);
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "protocolVersion": protocol_version,
                    "capabilities": { "tools": {} },
                    "serverInfo": {
                        "name": BUILTIN_SERVER,
                        "version": env!("CARGO_PKG_VERSION"),
                    },
                    "instructions": "Built-in Mixtape hub MCP server. Read skills, hooks, instructions, memory, MCP servers, and paired machines. Write tools commit locally to git with Mixtape-Change: mcp; changes reach your machines only after you review and tap your passkey on the hub.",
                }
            })
        }
        Some("ping") => json!({
            "jsonrpc": "2.0",
            "id": id,
            "result": {},
        }),
        Some("tools/list") => json!({
            "jsonrpc": "2.0",
            "id": id,
            "result": {
                "tools": schema::tools(),
            },
        }),
        Some("tools/call") => handle_tool_call(s, gw, machine, message, params).await,
        other => {
            let name = other.unwrap_or("");
            note(gw, machine, name, Some("method not found"));
            rpc::error(
                id,
                rpc::METHOD_NOT_FOUND,
                &format!("Method {:?} is not supported.", log::clean(name, 128)),
            )
        }
    }
}

async fn handle_tool_call(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    message: &rpc::Message,
    params: Option<&Value>,
) -> Value {
    let id = message.id.as_ref();
    let tool = message.tool.as_deref().unwrap_or("");
    let args = params
        .and_then(|p| p.get("arguments"))
        .cloned()
        .unwrap_or_else(|| json!({}));
    if !args.is_object() {
        note(gw, machine, tool, Some("invalid arguments"));
        return rpc::error(
            id,
            rpc::INVALID_PARAMS,
            "`params.arguments` must be a JSON object.",
        );
    }
    match dispatch_tool(s, machine, tool, args).await {
        ToolOutcome::Ok(value) => {
            note(gw, machine, tool, None);
            let text = serde_json::to_string_pretty(&value).unwrap_or_default();
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "content": [{ "type": "text", "text": text }],
                    "isError": false,
                }
            })
        }
        ToolOutcome::Err {
            audit_reason,
            message,
        } => {
            note(gw, machine, tool, Some(audit_reason));
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "content": [{ "type": "text", "text": message }],
                    "isError": true,
                }
            })
        }
        ToolOutcome::Unknown => {
            note(gw, machine, tool, Some("unknown tool"));
            rpc::error(
                id,
                rpc::INVALID_PARAMS,
                &format!("Unknown tool {:?}.", log::clean(tool, 128)),
            )
        }
    }
}

async fn dispatch_tool(s: &AppState, machine: &str, name: &str, args: Value) -> ToolOutcome {
    let agent = crate::change::Actor::Agent { machine };
    match name {
        "mixtape_status" => read::mixtape_status(s).await,
        "list_skills" => read::list_skills(s, args).await,
        "read_skill" => read::read_skill(s, args).await,
        "list_hooks" => read::list_hooks(s, args).await,
        "read_hook" => read::read_hook(s, args).await,
        "list_instructions" => read::list_instructions(s, args).await,
        "read_instruction" => read::read_instruction(s, args).await,
        "list_memory" => read::list_memory(s, args).await,
        "read_memory" => read::read_memory(s, args).await,
        "list_mcp_servers" => read::list_mcp_servers(s).await,
        "list_machines" => read::list_machines(s),
        "upsert_skill" => write::into_tool(s, write::upsert_skill(s, agent, args).await),
        "delete_skill" => write::into_tool(s, write::delete_skill(s, agent, args).await),
        "set_skill_placement" => {
            write::into_tool(s, write::set_skill_placement(s, agent, args).await)
        }
        "upsert_hook" => write::into_tool(s, write::upsert_hook(s, agent, args).await),
        "upsert_instruction" => {
            write::into_tool(s, write::upsert_instruction(s, agent, args).await)
        }
        "upsert_memory" => write::into_tool(s, write::upsert_memory(s, agent, args).await),
        "set_skill_agents" => write::into_tool(s, write::set_skill_agents(s, agent, args).await),
        "add_skill_from_github" => {
            write::into_tool(s, write::add_skill_from_github(s, agent, args).await)
        }
        "list_proposals" => {
            let list = crate::proposal_review::listed(s);
            ToolOutcome::ok(serde_json::json!({ "count": list.len(), "proposals": list }))
        }
        _ => ToolOutcome::Unknown,
    }
}
