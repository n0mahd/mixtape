//! Unified lazy MCP meta-endpoint (`/gateway/all`).
//!
//! Instead of loading every server's full tool schemas into every agent's prompt upfront,
//! agents can point at `<hub>/gateway/all` and use four tiny tools:
//! - `search`: keyword search across all servers authorized for this machine
//! - `describe`: load full input schemas for 1..20 `<server>.<tool>` paths on demand
//! - `call`: run one or up to 10 `<server>.<tool>` calls concurrently through the gateway
//! - `resume`: execute an approved `apr_...` tool call after owner review on the hub

use axum::body::Bytes;
use axum::http::{HeaderMap, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use serde_json::{Value, json};

use crate::catalog::ToolInfo;
use crate::{Gateway, bearer, json as json_resp, log, plain, rpc, tokens};

const DEFAULT_PROTOCOL: &str = "2025-03-26";
const MAX_DESCRIBE: usize = 20;
const MAX_BATCH_CALLS: usize = 10;

/// Handles one Streamable HTTP request to `/gateway/all`.
pub async fn handle(
    gw: &Gateway,
    hub_origin: &str,
    method: Method,
    headers: HeaderMap,
    body: Bytes,
) -> Response {
    let Some(token) = bearer(&headers) else {
        return plain(
            StatusCode::UNAUTHORIZED,
            "Send this machine's Mixtape gateway token as a Bearer token.\n",
        );
    };
    let Some(who) = gw.tokens.authenticate(token) else {
        gw.log.record(log::Entry {
            at: tokens::now(),
            machine: "unknown".into(),
            server: "all".into(),
            tool: String::new(),
            allowed: false,
            reason: "unknown or revoked token".into(),
            times: 1,
            call_ref: log::new_call_ref(),
            verdict: Some(log::Verdict::Denied),
            duration_ms: None,
            http_status: Some(401),
        });
        return plain(
            StatusCode::UNAUTHORIZED,
            "That gateway token is unknown or was revoked.\n",
        );
    };

    if method == Method::GET && body.is_empty() {
        return (
            StatusCode::METHOD_NOT_ALLOWED,
            [(header::ALLOW, "POST, DELETE")],
            "This endpoint sends nothing unasked; POST JSON-RPC requests.\n",
        )
            .into_response();
    }
    if method == Method::DELETE && body.is_empty() {
        return StatusCode::NO_CONTENT.into_response();
    }
    if method != Method::POST {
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
        return plain(
            StatusCode::BAD_REQUEST,
            "Mcp-Method or Mcp-Name doesn't match the message.\n",
        );
    }
    if !message.is_request() {
        return StatusCode::ACCEPTED.into_response();
    }

    let answer = dispatch(gw, hub_origin, &who.machine, &message).await;
    json_resp(StatusCode::OK, &answer)
}

async fn dispatch(gw: &Gateway, hub_origin: &str, machine: &str, msg: &rpc::Message) -> Value {
    let id = msg.id.as_ref();
    let params = msg.parsed.get("params");

    match msg.method.as_deref() {
        Some("initialize") => {
            let requested = params
                .and_then(|p| p.get("protocolVersion"))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|v| !v.is_empty() && v.len() <= 32 && v.is_ascii());
            json!({
                "jsonrpc": "2.0",
                "id": id,
                "result": {
                    "protocolVersion": requested.unwrap_or(DEFAULT_PROTOCOL),
                    "capabilities": { "tools": { "listChanged": false } },
                    "serverInfo": {
                        "name": "mixtape-gateway-all",
                        "version": env!("CARGO_PKG_VERSION"),
                    },
                    "instructions": "Unified Mixtape MCP gateway. Call `search` to discover tools across your hub's servers, `describe` to inspect schemas, `call` to run one or more `<server>.<tool>` paths, and `resume` after owner approval."
                }
            })
        }
        Some("ping") => json!({ "jsonrpc": "2.0", "id": id, "result": {} }),
        Some("tools/list") => json!({
            "jsonrpc": "2.0",
            "id": id,
            "result": { "tools": meta_tools() }
        }),
        Some("tools/call") => {
            let tool = msg.tool.as_deref().unwrap_or("");
            let args = params
                .and_then(|p| p.get("arguments"))
                .cloned()
                .unwrap_or_else(|| json!({}));
            let outcome = match tool {
                "search" => run_search(gw, machine, &args).await,
                "describe" => run_describe(gw, machine, &args).await,
                "call" => run_call(gw, hub_origin, machine, &args).await,
                "resume" => run_resume(gw, hub_origin, machine, &args).await,
                other => {
                    return rpc::error(
                        id,
                        rpc::INVALID_PARAMS,
                        &format!(
                            "Unknown meta-tool {:?}; use search, describe, call, or resume.",
                            log::clean(other, 64)
                        ),
                    );
                }
            };
            match outcome {
                Ok(v) => json!({
                    "jsonrpc": "2.0",
                    "id": id,
                    "result": {
                        "content": [{ "type": "text", "text": serde_json::to_string_pretty(&v).unwrap_or_default() }],
                        "structuredContent": v,
                        "isError": false
                    }
                }),
                Err(e) => json!({
                    "jsonrpc": "2.0",
                    "id": id,
                    "result": {
                        "content": [{ "type": "text", "text": e }],
                        "isError": true
                    }
                }),
            }
        }
        _ => rpc::error(
            id,
            rpc::METHOD_NOT_FOUND,
            "Unsupported method on /gateway/all.",
        ),
    }
}

async fn ensure_catalog_warm(gw: &Gateway, machine: &str, only_server: Option<&str>) {
    let servers = gw.servers();
    let mut to_probe = Vec::new();
    for (name, s) in servers.iter() {
        if !s.allows_machine(machine) {
            continue;
        }
        if let Some(filter) = only_server
            && name != filter
        {
            continue;
        }
        if gw.catalog.snapshot(name).is_none() {
            to_probe.push(name.clone());
        }
    }
    for name in to_probe {
        let _ =
            tokio::time::timeout(std::time::Duration::from_secs(6), gw.probe_server(&name)).await;
    }
}

async fn run_search(gw: &Gateway, machine: &str, args: &Value) -> Result<Value, String> {
    let server_filter = args
        .get("server")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty());
    let query = args
        .get("query")
        .and_then(Value::as_str)
        .unwrap_or("")
        .trim()
        .to_ascii_lowercase();
    let effect_filter = args
        .get("effect")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty());
    let limit = args
        .get("limit")
        .and_then(Value::as_u64)
        .map_or(20, |n| usize::try_from(n).unwrap_or(20).clamp(1, 50));
    let offset = args
        .get("offset")
        .and_then(Value::as_u64)
        .map_or(0, |n| usize::try_from(n).unwrap_or(0));

    ensure_catalog_warm(gw, machine, server_filter).await;

    let servers = gw.servers();
    let cached = gw.catalog.all();
    let terms: Vec<&str> = query.split_whitespace().collect();

    let mut matched: Vec<ToolInfo> = Vec::new();
    for (name, s) in servers.iter() {
        if !s.allows_machine(machine) {
            continue;
        }
        if let Some(sf) = server_filter
            && name != sf
        {
            continue;
        }
        let Some(entry) = cached.get(name) else {
            continue;
        };
        for tool in &entry.tools {
            if !s.allows_tool(&tool.name) {
                continue;
            }
            if let Some(ef) = effect_filter
                && tool.effect.slug() != ef
            {
                continue;
            }
            if !terms.is_empty() {
                let hay = format!(
                    "{} {} {} {}",
                    tool.server,
                    tool.name,
                    tool.description,
                    tool.param_names().join(" ")
                )
                .to_ascii_lowercase();
                if !terms.iter().all(|t| hay.contains(t)) {
                    continue;
                }
            }
            matched.push(tool.clone());
        }
    }

    let total = matched.len();
    let items: Vec<Value> = matched
        .into_iter()
        .skip(offset)
        .take(limit)
        .map(|t| {
            let desc: String = t.description.chars().take(200).collect();
            let requires_approval = servers
                .get(&t.server)
                .is_some_and(|s| s.requires_approval(&t.name, t.effect.is_destructive()));
            json!({
                "path": t.path(),
                "server": t.server,
                "tool": t.name,
                "effect": t.effect.slug(),
                "requires_approval": requires_approval,
                "description": desc,
                "params": t.param_names(),
            })
        })
        .collect();
    let next_offset = (offset + items.len() < total).then_some(offset + items.len());
    Ok(json!({
        "total": total,
        "items": items,
        "next_offset": next_offset,
    }))
}

async fn run_describe(gw: &Gateway, machine: &str, args: &Value) -> Result<Value, String> {
    let Some(paths) = args.get("paths").and_then(Value::as_array) else {
        return Err("`paths` must be an array of 1 to 20 `<server>.<tool>` strings.".to_owned());
    };
    if paths.is_empty() || paths.len() > MAX_DESCRIBE {
        return Err(format!("`paths` must hold 1 to {MAX_DESCRIBE} entries."));
    }
    let servers = gw.servers();
    let mut probed = std::collections::BTreeSet::new();
    for p in paths.iter().filter_map(Value::as_str) {
        if let Some((sv, _)) = p.split_once('.')
            && servers.get(sv).is_some_and(|s| s.allows_machine(machine))
            && gw.catalog.snapshot(sv).is_none()
            && probed.insert(sv.to_owned())
        {
            let _ =
                tokio::time::timeout(std::time::Duration::from_secs(6), gw.probe_server(sv)).await;
        }
    }

    let cached = gw.catalog.all();
    let mut found = Vec::new();
    let mut missing = Vec::new();
    for raw in paths {
        let Some(path) = raw.as_str() else {
            continue;
        };
        let Some((sv, tool_name)) = path.split_once('.') else {
            missing.push(path.to_owned());
            continue;
        };
        let Some(server) = servers.get(sv).filter(|s| s.allows_machine(machine)) else {
            missing.push(path.to_owned());
            continue;
        };
        if !server.allows_tool(tool_name) {
            missing.push(path.to_owned());
            continue;
        }
        let Some(tool) = cached
            .get(sv)
            .and_then(|c| c.tools.iter().find(|t| t.name == tool_name))
        else {
            missing.push(path.to_owned());
            continue;
        };
        found.push(json!({
            "path": tool.path(),
            "server": tool.server,
            "tool": tool.name,
            "description": tool.description,
            "effect": tool.effect.slug(),
            "requires_approval": server.requires_approval(&tool.name, tool.effect.is_destructive()),
            "inputSchema": tool.input_schema,
        }));
    }
    Ok(json!({ "tools": found, "missing": missing }))
}

async fn run_call(
    gw: &Gateway,
    hub_origin: &str,
    machine: &str,
    args: &Value,
) -> Result<Value, String> {
    let list: Vec<(String, Value)> = if let Some(arr) = args.get("calls").and_then(Value::as_array)
    {
        if arr.is_empty() || arr.len() > MAX_BATCH_CALLS {
            return Err(format!("`calls` must hold 1 to {MAX_BATCH_CALLS} entries."));
        }
        arr.iter()
            .map(parse_call_item)
            .collect::<Result<Vec<_>, _>>()?
    } else if let Some(single) = args.get("calls").filter(|v| v.is_object()) {
        vec![parse_call_item(single)?]
    } else if args.get("path").is_some() {
        vec![parse_call_item(args)?]
    } else {
        return Err(
            "Pass `{ path: \"server.tool\", arguments: {...} }` or `{ calls: [...] }`.".to_owned(),
        );
    };

    let single = !args.get("calls").is_some_and(Value::is_array);
    let mut futs = Vec::with_capacity(list.len());
    for (path, arguments) in list {
        futs.push(async move {
            let Some((server, tool)) = path.split_once('.') else {
                return json!({ "path": path, "ok": false, "error": "Path must be `<server>.<tool>`." });
            };
            match gw
                .invoke_tool_for_machine(machine, server, tool, arguments, hub_origin, false)
                .await
            {
                Ok(val) => json!({ "path": path, "ok": true, "result": val }),
                Err(err) => json!({ "path": path, "ok": false, "error": err }),
            }
        });
    }
    let results = futures_util::future::join_all(futs).await;
    if single {
        Ok(results.into_iter().next().unwrap_or(Value::Null))
    } else {
        Ok(json!({ "results": results }))
    }
}

async fn run_resume(
    gw: &Gateway,
    hub_origin: &str,
    machine: &str,
    args: &Value,
) -> Result<Value, String> {
    let Some(request_id) = args
        .get("request_id")
        .or_else(|| args.get("requestId"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
    else {
        return Err("Pass `request_id` (an `apr_...` ID from a paused approval).".to_owned());
    };
    gw.resume_approval(machine, request_id, hub_origin).await
}

fn parse_call_item(v: &Value) -> Result<(String, Value), String> {
    let path = v
        .get("path")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .ok_or_else(|| "Each call needs a `path` such as `linear.list_issues`.".to_owned())?
        .to_owned();
    let arguments = v
        .get("arguments")
        .or_else(|| v.get("input"))
        .cloned()
        .unwrap_or_else(|| json!({}));
    Ok((path, arguments))
}

fn meta_tools() -> Value {
    json!([
        {
            "name": "search",
            "description": "Search available MCP tools across all Mixtape gateway servers authorized for this machine.",
            "annotations": { "readOnlyHint": true },
            "inputSchema": {
                "type": "object",
                "properties": {
                    "query": { "type": "string", "description": "Keywords matching server, tool name, description, or parameters." },
                    "server": { "type": "string", "description": "Limit results to one server slug." },
                    "effect": { "type": "string", "enum": ["read_only", "mutates", "destructive", "unknown"] },
                    "limit": { "type": "integer", "minimum": 1, "maximum": 50 },
                    "offset": { "type": "integer", "minimum": 0 }
                }
            }
        },
        {
            "name": "describe",
            "description": "Fetch full descriptions and JSON input schemas for 1 to 20 `<server>.<tool>` paths.",
            "annotations": { "readOnlyHint": true },
            "inputSchema": {
                "type": "object",
                "properties": {
                    "paths": {
                        "type": "array",
                        "items": { "type": "string" },
                        "minItems": 1,
                        "maxItems": 20
                    }
                },
                "required": ["paths"]
            }
        },
        {
            "name": "call",
            "description": "Invoke one `<server>.<tool>` or an array of independent calls concurrently through Mixtape's gateway.",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "path": { "type": "string", "description": "Single tool path `<server>.<tool>`." },
                    "arguments": { "type": "object", "description": "Arguments for a single tool call." },
                    "calls": {
                        "description": "One `{ path, arguments }` object or an array of up to 10 calls to run concurrently."
                    }
                }
            }
        },
        {
            "name": "resume",
            "description": "Execute a tool call that paused for owner approval (`apr_...`) once approved on the hub.",
            "inputSchema": {
                "type": "object",
                "properties": {
                    "request_id": { "type": "string", "description": "Approval ID (`apr_...`) returned when the call paused." }
                },
                "required": ["request_id"]
            }
        }
    ])
}
