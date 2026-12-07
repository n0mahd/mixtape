//! Stdio-to-Streamable-HTTP bridge (`mixtaped mcp-proxy [server|all]`).
//!
//! Lets stdio-only MCP clients (such as Codex and Antigravity) talk to any hub-hosted or
//! remote server on `<hub>/gateway/<server>` — or to the unified lazy meta-endpoint
//! `<hub>/gateway/all` — reading this machine's 0600 gateway token directly from disk so
//! no token ever lands in a harness config file.

use std::process::ExitCode;
use std::time::Duration;

use reqwest::blocking::Client;
use serde_json::Value;

use crate::config::{Config, Paths};
use crate::gateway;

/// Runs the stdio JSON-RPC proxy loop against `<hub>/gateway/<server>`.
///
/// # Errors
/// If this machine isn't paired, has no gateway token yet, or `server` isn't a valid slug.
pub fn run(paths: &Paths, server: &str) -> Result<ExitCode, String> {
    if server.is_empty()
        || server.len() > 64
        || !server
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
    {
        return Err(
            "server must be a lowercase slug (such as `all`, `mixtape`, or a server from mcp.toml)"
                .to_owned(),
        );
    }
    let config = Config::load(&paths.config)?;
    let token_path = paths.home.join(gateway::DIR).join("token");
    let token = std::fs::read_to_string(&token_path)
        .map_err(|_| {
            "no gateway token on this machine yet; run `mixtaped run` after pairing".to_owned()
        })?
        .trim()
        .to_owned();
    if token.is_empty() {
        return Err("gateway token file is empty; run `mixtaped run`".to_owned());
    }
    let url = format!("{}{server}", gateway::base(&config.hub));
    let client = Client::builder()
        .redirect(reqwest::redirect::Policy::none())
        .connect_timeout(Duration::from_secs(10))
        .timeout(Duration::from_mins(5))
        .build()
        .map_err(|e| format!("couldn't build HTTP client: {e}"))?;

    let stdin = std::io::stdin();
    let stdout = std::io::stdout();
    proxy_loop(&client, &url, &token, stdin.lock(), stdout.lock())?;
    Ok(ExitCode::SUCCESS)
}

/// Core newline-delimited JSON-RPC bridge loop, separated from stdio for testing.
///
/// # Errors
/// When reading from `input` or writing to `output` fails.
pub fn proxy_loop<R: std::io::BufRead, W: std::io::Write>(
    client: &Client,
    url: &str,
    token: &str,
    mut input: R,
    mut output: W,
) -> Result<(), String> {
    let mut session_id: Option<String> = None;
    let mut line = String::new();
    loop {
        line.clear();
        let n = input
            .read_line(&mut line)
            .map_err(|e| format!("stdin read failed: {e}"))?;
        if n == 0 {
            break;
        }
        let trimmed = line.trim();
        if trimmed.is_empty() {
            continue;
        }
        let parsed: Value = if let Ok(v) = serde_json::from_str(trimmed) {
            v
        } else {
            let err = serde_json::json!({
                "jsonrpc": "2.0",
                "id": Value::Null,
                "error": { "code": -32700, "message": "Invalid JSON on stdin." }
            });
            writeln!(output, "{err}").map_err(|e| e.to_string())?;
            output.flush().map_err(|e| e.to_string())?;
            continue;
        };
        let req_id = parsed.get("id").cloned();

        let mut req = client
            .post(url)
            .header("Authorization", format!("Bearer {token}"))
            .header("Content-Type", "application/json")
            .header("Accept", "application/json, text/event-stream")
            .body(trimmed.to_owned());
        if let Some(sid) = &session_id {
            req = req.header("Mcp-Session-Id", sid);
        }

        let resp = match req.send() {
            Ok(r) => r,
            Err(e) => {
                if let Some(id) = req_id {
                    let err = serde_json::json!({
                        "jsonrpc": "2.0",
                        "id": id,
                        "error": { "code": -32603, "message": format!("Gateway unreachable: {}", e.without_url()) }
                    });
                    writeln!(output, "{err}").map_err(|e| e.to_string())?;
                    output.flush().map_err(|e| e.to_string())?;
                }
                continue;
            }
        };
        if let Some(sid) = resp
            .headers()
            .get("mcp-session-id")
            .and_then(|v| v.to_str().ok())
        {
            session_id = Some(sid.to_owned());
        }
        let status = resp.status();
        let sse = resp
            .headers()
            .get("content-type")
            .and_then(|v| v.to_str().ok())
            .is_some_and(|t| t.starts_with("text/event-stream"));
        let body = resp.text().unwrap_or_default();

        if status.as_u16() == 202 || body.trim().is_empty() {
            continue;
        }
        if !status.is_success() {
            if let Some(id) = req_id {
                let msg = body.trim();
                let err = serde_json::json!({
                    "jsonrpc": "2.0",
                    "id": id,
                    "error": {
                        "code": -32603,
                        "message": if msg.is_empty() { format!("Gateway returned HTTP {status}") } else { msg.to_owned() }
                    }
                });
                writeln!(output, "{err}").map_err(|e| e.to_string())?;
                output.flush().map_err(|e| e.to_string())?;
            }
            continue;
        }
        for payload in extract_messages(&body, sse) {
            writeln!(output, "{payload}").map_err(|e| e.to_string())?;
        }
        output.flush().map_err(|e| e.to_string())?;
    }
    Ok(())
}

/// Extracts compact JSON-RPC lines from either a plain JSON response or an SSE stream.
#[must_use]
pub fn extract_messages(body: &str, sse: bool) -> Vec<String> {
    if !sse {
        let trimmed = body.trim();
        if trimmed.is_empty() {
            return Vec::new();
        }
        return match serde_json::from_str::<Value>(trimmed) {
            Ok(v) => vec![serde_json::to_string(&v).unwrap_or_else(|_| trimmed.to_owned())],
            Err(_) => vec![trimmed.replace(['\r', '\n'], " ")],
        };
    }
    let normalized = body.replace("\r\n", "\n");
    let mut out = Vec::new();
    for event in normalized.split("\n\n") {
        let mut data = Vec::new();
        for line in event.lines() {
            if let Some(d) = line.strip_prefix("data:") {
                data.push(d.strip_prefix(' ').unwrap_or(d));
            }
        }
        if data.is_empty() {
            continue;
        }
        let joined = data.join("\n");
        let trimmed = joined.trim();
        if trimmed.is_empty() {
            continue;
        }
        if let Ok(v) = serde_json::from_str::<Value>(trimmed) {
            out.push(serde_json::to_string(&v).unwrap_or_else(|_| trimmed.to_owned()));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn extracts_json_and_sse_messages_cleanly() {
        let plain = extract_messages(
            "{\n  \"jsonrpc\": \"2.0\",\n  \"id\": 1,\n  \"result\": {}\n}",
            false,
        );
        assert_eq!(plain.len(), 1);
        assert!(!plain[0].contains('\n'));

        let sse = "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"ok\":true}}\n\n: ping\n\n";
        let events = extract_messages(sse, true);
        assert_eq!(events.len(), 1);
        assert!(events[0].contains("\"ok\":true"));
    }
}
