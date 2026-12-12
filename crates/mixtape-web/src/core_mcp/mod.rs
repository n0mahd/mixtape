//! Built-in Core Mixtape MCP Server (`/gateway/mixtape`).
//!
//! Speaks MCP Streamable HTTP (JSON-RPC 2.0 over POST) authenticated strictly with each
//! paired machine's gateway token (`Authorization: Bearer atg_…`). Every `tools/call` is
//! logged to the gateway use log (machine, server `"mixtape"`, tool, verdict — never
//! arguments or results).
//!
//! Write tools commit atomically to git with the `Mixtape-Change: mcp` trailer and never
//! sign or store a `VerifiedRelease` themselves. While the owner's background sync is on,
//! the hub's sync worker sends each commit under the full-scope delegation the owner's
//! passkey signed (decision 0108); while it is paused, they wait for the owner to resume.
//!
//! Because an agent can be steered by text it reads, this surface is narrower than the
//! owner's (decision 0109): it writes no live hook of its own (no `upsert_hook`: a hook is
//! a script every paired machine runs; agents instead call `propose_hook` to stage a
//! non-executable proposal outside git for owner passkey approval), never sets an execute
//! bit on what it sends, and refuses a secret or any text the content scanner
//! ([`mixtape_core::scan`]) flags in what it writes. `bring_in` (`review`) folds in what
//! the hub itself found outside Mixtape, named by id and copied as it is, leaving anything
//! flagged or keyed (and every hook proposal) for the owner.

mod artifacts;
mod context;
pub(crate) mod read;
pub(crate) mod review;
mod schema;
pub(crate) mod write;

use axum::body::Bytes;
use axum::http::{HeaderMap, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_core::catalog::mcp::BUILTIN_SERVER;
use mixtape_gateway::{Gateway, bearer, json, log, plain, rpc, tokens};
use serde_json::{Value, json};

use crate::AppState;

/// Default MCP protocol version when the client doesn't specify one.
const DEFAULT_PROTOCOL_VERSION: &str = "2025-03-26";

/// How an agent's commit reaches the owner's machines. Background sync (decision 0108)
/// sends it automatically; without an active delegation, sync is paused or off.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Reach {
    Sends,
    Paused,
}

impl Reach {
    pub(crate) fn of(s: &AppState) -> Self {
        use mixtape_core::release::DelegationScope;
        match s
            .writer
            .as_ref()
            .and_then(|w| w.delegation.scope(crate::clients::now()))
        {
            Some(DelegationScope::Full) => Self::Sends,
            None => Self::Paused,
        }
    }

    /// Whether background sync sends what an agent commits; nudges it when it does.
    pub(super) fn sends(self, s: &AppState) -> bool {
        if self == Self::Sends {
            crate::distribute::worker::nudge(s);
        }
        self == Self::Sends
    }

    /// What happens to a commit that isn't sent at once, with the hub's address (`origin`,
    /// no trailing slash). `None` when background sync sends it.
    pub(crate) fn waiting(self, origin: &str) -> Option<String> {
        match self {
            Self::Sends => None,
            Self::Paused => Some(format!(
                "Background sync is paused, so it reaches machines once the owner resumes sync at {origin}/settings#sync."
            )),
        }
    }
}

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

/// Whether `name` is a read-only tool allowed under the `mixtape:read` OAuth scope.
/// Uses an explicit read-only allowlist (fail-closed) so newly added write tools can never
/// accidentally leak to read-only grants.
#[must_use]
pub(crate) fn is_read_only_tool(name: &str) -> bool {
    matches!(
        name,
        "mixtape_status"
            | "list_skills"
            | "read_skill"
            | "list_hooks"
            | "read_hook"
            | "list_instructions"
            | "read_instruction"
            | "list_memory"
            | "read_memory"
            | "list_mcp_servers"
            | "list_machines"
            | "list_review_items"
            | "list_proposals"
            | "list_artifacts"
            | "read_artifact"
            | "read_artifact_file"
            | "list_artifact_comments"
            | "list_subagents"
            | "read_subagent"
    )
}

/// Whether `name` is a known write/mutating tool handled by `dispatch_tool`.
#[must_use]
pub(crate) fn is_write_tool(name: &str) -> bool {
    matches!(
        name,
        "bring_in"
            | "upsert_skill"
            | "delete_skill"
            | "set_skill_placement"
            | "upsert_instruction"
            | "upsert_memory"
            | "set_skill_agents"
            | "add_skill_from_github"
            | "propose_edit"
            | "propose_hook"
            | "request_secret_link"
            | "publish_artifact"
            | "promote_artifact"
            | "reply_artifact_comment"
            | "upsert_subagent"
            | "delete_subagent"
    )
}

pub(super) fn note(gw: &Gateway, machine: &str, tool: &str, refused: Option<&str>) {
    gw.log.record(log::Entry {
        at: tokens::now(),
        machine: log::clean(machine, 64),
        server: BUILTIN_SERVER.to_owned(),
        tool: log::clean(tool, 128),
        allowed: refused.is_none(),
        reason: refused.unwrap_or_default().to_owned(),
        times: 1,
        call_ref: log::new_call_ref(),
        verdict: Some(if refused.is_none() {
            log::Verdict::Allowed
        } else {
            log::Verdict::Denied
        }),
        duration_ms: None,
        http_status: None,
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

    handle_authenticated(s, gw, &who.machine, true, method, headers, body).await
}

/// Handles one already-authenticated Streamable HTTP MCP request for either
/// `/gateway/mixtape` (paired machine gateway token, `can_write = true`) or
/// `/mcp` (OAuth 2.1 bearer token, `can_write` governed by granted scope).
pub(crate) async fn handle_authenticated(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    can_write: bool,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    if method == Method::GET && body.is_empty() {
        return (
            StatusCode::METHOD_NOT_ALLOWED,
            [(header::ALLOW, "POST, DELETE")],
            "Send JSON-RPC requests with POST.\n",
        )
            .into_response();
    }
    if method == Method::DELETE && body.is_empty() {
        return StatusCode::NO_CONTENT.into_response();
    }
    if method != Method::POST {
        note(gw, machine, "", Some("method not allowed"));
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
            machine,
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

    let answer = handle_request(s, gw, machine, can_write, &message, &message.parsed).await;
    json(StatusCode::OK, &answer)
}

async fn handle_request(
    s: &AppState,
    gw: &Gateway,
    machine: &str,
    can_write: bool,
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
            let instructions = context::instructions(s, can_write).await;
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "protocolVersion": protocol_version,
                    "capabilities": {
                        "tools": {},
                        "prompts": {},
                        "resources": {},
                    },
                    "serverInfo": {
                        "name": BUILTIN_SERVER,
                        "version": env!("CARGO_PKG_VERSION"),
                    },
                    "instructions": instructions,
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
                "tools": schema::tools_for_scope(
                    crate::artifacts::active(s).is_some(),
                    crate::subagent_pages::enabled(s),
                    can_write,
                ),
            },
        }),
        Some("tools/call") => handle_tool_call(s, gw, machine, can_write, message, params).await,
        Some("prompts/list") => context::handle_prompts_list(s, gw, machine, id).await,
        Some("prompts/get") => context::handle_prompts_get(s, gw, machine, id, params).await,
        Some("resources/list") => context::handle_resources_list(s, gw, machine, id).await,
        Some("resources/read") => context::handle_resources_read(s, gw, machine, id, params).await,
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
    can_write: bool,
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
    if !can_write && !is_read_only_tool(tool) {
        if is_write_tool(tool) {
            note(gw, machine, tool, Some("read-only scope"));
            return json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "content": [{
                        "type": "text",
                        "text": "This connection only has read-only access (mixtape:read). Reconnect and allow Read & write access to modify Mixtape."
                    }],
                    "isError": true,
                }
            });
        }
        note(gw, machine, tool, Some("unknown tool"));
        return rpc::error(
            id,
            rpc::INVALID_PARAMS,
            &format!("Unknown tool {:?}.", log::clean(tool, 128)),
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
        "list_review_items" => review::list_review_items(s).await,
        "bring_in" => review::bring_in(s, machine, args).await,
        "upsert_skill" => write::upsert_skill_tool(s, machine, args).await,
        "delete_skill" => write::into_tool(s, write::delete_skill(s, agent, args).await),
        "set_skill_placement" => {
            write::into_tool(s, write::set_skill_placement(s, agent, args).await)
        }
        "propose_edit" => write::propose_edit(s, machine, args).await,
        // No `upsert_hook`: a hook is a script every paired machine runs, so only the owner
        // commits one (the hub's editor, `mxtp hooks` with a CLI token, or passkey-approved
        // `propose_hook` review).
        "propose_hook" => crate::hook_ops::propose_hook(s, machine, args).await,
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
        "request_secret_link" => request_secret_link(s, machine, &args),
        // Artifacts (decision 0111), as an agent: no tool changes who sees an artifact or
        // deletes one. While Artifacts is off each answers "artifacts off".
        "list_artifacts" => artifacts::list_artifacts(s, machine).await,
        "read_artifact" => artifacts::read_artifact(s, machine, args).await,
        "read_artifact_file" => artifacts::read_artifact_file(s, machine, args).await,
        "publish_artifact" => artifacts::publish_artifact(s, machine, args).await,
        "promote_artifact" => artifacts::promote_artifact(s, machine, args).await,
        "list_artifact_comments" => artifacts::list_artifact_comments(s, machine, args).await,
        "reply_artifact_comment" => artifacts::reply_artifact_comment(s, machine, args).await,
        "list_subagents" => read::list_subagents(s).await,
        "read_subagent" => read::read_subagent(s, args).await,
        "upsert_subagent" => write::into_tool(s, write::upsert_subagent(s, agent, args).await),
        "delete_subagent" => write::into_tool(s, write::delete_subagent(s, agent, args).await),
        _ => ToolOutcome::Unknown,
    }
}

fn request_secret_link(s: &AppState, machine: &str, args: &Value) -> ToolOutcome {
    let (Some(w), Some(gw)) = (&s.writer, &s.gateway) else {
        return ToolOutcome::err("gateway off", "The hub's MCP gateway isn't enabled.");
    };
    let note = args
        .get("note")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim();
    let kind = if let Some(key_name) = args
        .get("key_name")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|v| !v.is_empty())
    {
        if !mixtape_core::catalog::mcp_gateway::valid_key_name(key_name) {
            return ToolOutcome::err(
                "bad key_name",
                "key_name must be lowercase letters, digits, '.', '-' or '_', up to 64 bytes.",
            );
        }
        mixtape_gateway::oauth::ConnectKind::Secret {
            key_name: key_name.to_owned(),
        }
    } else if let Some(server) = args
        .get("oauth_server")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|v| !v.is_empty())
    {
        if !gw
            .servers()
            .get(server)
            .is_some_and(mixtape_gateway::Server::is_oauth)
        {
            return ToolOutcome::err(
                "not oauth server",
                format!("No OAuth2 MCP server named {server:?} in the latest signed update."),
            );
        }
        mixtape_gateway::oauth::ConnectKind::OAuth {
            server: server.to_owned(),
        }
    } else {
        return ToolOutcome::err(
            "missing target",
            "Pass either `key_name` (a keystore secret name) or `oauth_server` (an OAuth2 server slug).",
        );
    };
    let link = gw.oauth.create_connect_link(kind, machine, note);
    let url = format!(
        "{}/mcp/connect/{}",
        w.origin().trim_end_matches('/'),
        link.id
    );
    ToolOutcome::ok(json!({
        "link_id": link.id,
        "connect_url": url,
        "expires_at": link.expires_at,
        "instructions": "Give connect_url to the owner so they can enter the secret or finish OAuth in their hub browser without pasting secrets into chat."
    }))
}
