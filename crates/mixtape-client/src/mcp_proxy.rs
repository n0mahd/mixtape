//! Stdio-to-Streamable-HTTP MCP bridge (`mxtp mcp-stdio [--server <name>]` and
//! `mxtp mcp-proxy [server|all]`).
//!
//! Lets stdio-only MCP clients (such as Claude Desktop, Codex, Antigravity, and T3 Code)
//! talk to the built-in Mixtape server (`<hub>/gateway/mixtape`), any hub-hosted or remote
//! server (`<hub>/gateway/<server>`), or the unified lazy meta-endpoint (`<hub>/gateway/all`),
//! reading this machine's 0600 gateway token directly from disk so no secret ever lands in a
//! harness config file.

use std::io::{BufRead, Read as _, Write};
use std::process::ExitCode;

use mixtape_core::catalog::mcp::BUILTIN_SERVER;
use mixtape_core::kernel::Slug;
use reqwest::blocking::Client;
use serde_json::Value;

use crate::config::{Config, Paths};
use crate::{gateway, http};

/// Maximum size of a single newline-delimited JSON-RPC message read from `stdin` (4 MiB).
pub const MAX_LINE_BYTES: usize = 4 * 1024 * 1024;

/// Maximum size of a single HTTP response body accepted from the hub gateway (16 MiB).
const MAX_RESPONSE_BYTES: usize = 16 * 1024 * 1024;

/// Maximum length of a non-2xx gateway error body echoed in a JSON-RPC error message.
const MAX_ERROR_DETAIL_BYTES: usize = 1024;

fn truncate_error_detail(msg: &str, max_bytes: usize) -> String {
    if msg.len() <= max_bytes {
        return msg.to_owned();
    }
    let suffix = "…";
    let keep = max_bytes.saturating_sub(suffix.len());
    let mut end = keep.min(msg.len());
    while end > 0 && !msg.is_char_boundary(end) {
        end -= 1;
    }
    format!("{}{suffix}", &msg[..end])
}

/// Validates a gateway server name strictly as a lowercase kebab-case slug (no path
/// separators, traversal, or control characters).
///
/// # Errors
/// When `server` is empty, longer than 64 bytes, or not a valid [`Slug`].
pub fn validate_server_name(server: &str) -> Result<Slug, String> {
    Slug::new(server).map_err(|_| {
        "server must be a lowercase slug (such as `mixtape`, `all`, or a server from mcp.toml)"
            .to_owned()
    })
}

/// Parses `mxtp mcp-stdio [--server <name>]` arguments and runs the stdio bridge.
/// Defaults to `"mixtape"` (`<hub>/gateway/mixtape`).
///
/// # Errors
/// When flags are invalid, the server name isn't a valid slug, this machine isn't paired,
/// or no gateway token is present yet.
pub fn run_stdio(paths: &Paths, args: &[&str]) -> Result<ExitCode, String> {
    let server = match args {
        [] => BUILTIN_SERVER,
        ["--server", name] => *name,
        [flag] => flag
            .strip_prefix("--server=")
            .ok_or_else(|| "usage: mxtp mcp-stdio [--server <name>]".to_owned())?,
        _ => return Err("usage: mxtp mcp-stdio [--server <name>]".to_owned()),
    };
    run(paths, server)
}

/// Runs the stdio JSON-RPC proxy loop against `<hub>/gateway/<server>`.
///
/// # Errors
/// If this machine isn't paired, has no gateway token yet, or `server` isn't a valid slug.
pub fn run(paths: &Paths, server: &str) -> Result<ExitCode, String> {
    let server = validate_server_name(server)?;
    if !paths.config.exists() {
        return Err(
            "this machine isn't paired with a Mixtape hub yet; run `mxtp pair` first".to_owned(),
        );
    }
    let config = Config::load(&paths.config)?;
    let token_path = paths.home.join(gateway::DIR).join("token");
    let token = std::fs::read_to_string(&token_path)
        .map_err(|_| {
            "no gateway token on this machine yet; run `mxtp run` after pairing".to_owned()
        })?
        .trim()
        .to_owned();
    if token.is_empty() {
        return Err("gateway token file is empty; run `mxtp run`".to_owned());
    }
    let url = format!("{}{}", gateway::base(&config.hub), server.as_str());
    let client = http::gateway_client()?;

    let stdin = std::io::stdin();
    let stdout = std::io::stdout();
    let stderr = std::io::stderr();
    proxy_loop_with_err(
        &client,
        &url,
        &token,
        stdin.lock(),
        stdout.lock(),
        stderr.lock(),
    )?;
    Ok(ExitCode::SUCCESS)
}

/// Core newline-delimited JSON-RPC bridge loop, separated from stdio for testing.
///
/// # Errors
/// When reading from `input` or writing to `output` fails.
pub fn proxy_loop<R: BufRead, W: Write>(
    client: &Client,
    url: &str,
    token: &str,
    input: R,
    output: W,
) -> Result<(), String> {
    proxy_loop_with_err(client, url, token, input, output, std::io::sink())
}

/// Core newline-delimited JSON-RPC bridge loop with explicit diagnostic writer (`err_out`)
/// and [`MAX_LINE_BYTES`] framing cap.
///
/// # Errors
/// When reading from `input` or writing to `output` fails.
pub fn proxy_loop_with_err<R: BufRead, W: Write, E: Write>(
    client: &Client,
    url: &str,
    token: &str,
    input: R,
    output: W,
    err_out: E,
) -> Result<(), String> {
    proxy_loop_bounded(client, url, token, input, output, err_out, MAX_LINE_BYTES)
}

enum LineRead {
    Eof,
    Line(Vec<u8>),
    TooLong,
}

/// Reads a single newline-delimited frame up to `max_bytes`. If a line exceeds `max_bytes`,
/// discards bytes up to the next `\n` (or EOF) so subsequent lines remain aligned.
fn read_bounded_line<R: BufRead>(input: &mut R, max_bytes: usize) -> Result<LineRead, String> {
    let mut buf = Vec::new();
    let mut exceeded = false;
    loop {
        let chunk = match input.fill_buf() {
            Ok(chunk) => chunk,
            Err(e) if e.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(e) => return Err(format!("stdin read failed: {e}")),
        };
        if chunk.is_empty() {
            if exceeded {
                return Ok(LineRead::TooLong);
            }
            if buf.is_empty() {
                return Ok(LineRead::Eof);
            }
            return Ok(LineRead::Line(buf));
        }
        let nl = chunk.iter().position(|&b| b == b'\n');
        let take = nl.map_or(chunk.len(), |pos| pos + 1);
        if !exceeded {
            if buf.len() + take > max_bytes {
                exceeded = true;
                buf.clear();
            } else {
                buf.extend_from_slice(&chunk[..take]);
            }
        }
        input.consume(take);
        if nl.is_some() {
            return Ok(if exceeded {
                LineRead::TooLong
            } else {
                LineRead::Line(buf)
            });
        }
    }
}

fn write_json_error<W: Write>(
    output: &mut W,
    id: &Value,
    code: i64,
    message: &str,
) -> Result<(), String> {
    let err = serde_json::json!({
        "jsonrpc": "2.0",
        "id": id,
        "error": { "code": code, "message": message }
    });
    writeln!(output, "{err}").map_err(|e| e.to_string())?;
    output.flush().map_err(|e| e.to_string())
}

struct Bridge<'a> {
    client: &'a Client,
    url: &'a str,
    token: &'a str,
    session_id: Option<String>,
}

impl Bridge<'_> {
    fn forward<W: Write, E: Write>(
        &mut self,
        trimmed: &str,
        req_id: Option<&Value>,
        output: &mut W,
        err_out: &mut E,
    ) -> Result<(), String> {
        let mut req = self
            .client
            .post(self.url)
            .header("Authorization", format!("Bearer {}", self.token))
            .header("Content-Type", "application/json")
            .header("Accept", "application/json, text/event-stream")
            .body(trimmed.to_owned());
        if let Some(sid) = self.session_id.as_deref() {
            req = req.header("Mcp-Session-Id", sid);
        }

        let resp = match req.send() {
            Ok(r) => r,
            Err(e) => {
                let clean = e.without_url().to_string();
                let _ = writeln!(err_out, "mxtp mcp-stdio: gateway unreachable: {clean}");
                if let Some(id) = req_id {
                    write_json_error(output, id, -32603, &format!("Gateway unreachable: {clean}"))?;
                }
                return Ok(());
            }
        };
        if let Some(sid) = resp
            .headers()
            .get("mcp-session-id")
            .and_then(|v| v.to_str().ok())
        {
            self.session_id = Some(sid.to_owned());
        }
        let status = resp.status();
        let sse = resp
            .headers()
            .get("content-type")
            .and_then(|v| v.to_str().ok())
            .is_some_and(|t| {
                t.trim()
                    .to_ascii_lowercase()
                    .starts_with("text/event-stream")
            });

        let mut body_bytes = Vec::new();
        if let Err(e) = resp
            .take((MAX_RESPONSE_BYTES + 1) as u64)
            .read_to_end(&mut body_bytes)
        {
            let _ = writeln!(
                err_out,
                "mxtp mcp-stdio: failed reading gateway response: {e}"
            );
            if let Some(id) = req_id {
                write_json_error(output, id, -32603, "Failed reading gateway response.")?;
            }
            return Ok(());
        }
        if body_bytes.len() > MAX_RESPONSE_BYTES {
            let _ = writeln!(
                err_out,
                "mxtp mcp-stdio: gateway response exceeded {MAX_RESPONSE_BYTES} bytes"
            );
            if let Some(id) = req_id {
                write_json_error(
                    output,
                    id,
                    -32603,
                    "Gateway response exceeded the size limit.",
                )?;
            }
            return Ok(());
        }
        let body = String::from_utf8_lossy(&body_bytes);

        if !status.is_success() {
            let msg = body.trim();
            let detail = if msg.is_empty() {
                format!("Gateway returned HTTP {status}")
            } else {
                truncate_error_detail(msg, MAX_ERROR_DETAIL_BYTES)
            };
            let _ = writeln!(err_out, "mxtp mcp-stdio: HTTP {status}");
            if let Some(id) = req_id {
                write_json_error(output, id, -32603, &detail)?;
            }
            return Ok(());
        }
        if status.as_u16() == 202 || body.trim().is_empty() {
            return Ok(());
        }
        for payload in extract_messages(&body, sse) {
            writeln!(output, "{payload}").map_err(|e| e.to_string())?;
        }
        output.flush().map_err(|e| e.to_string())
    }
}

fn proxy_loop_bounded<R: BufRead, W: Write, E: Write>(
    client: &Client,
    url: &str,
    token: &str,
    mut input: R,
    mut output: W,
    mut err_out: E,
    max_line_bytes: usize,
) -> Result<(), String> {
    let mut bridge = Bridge {
        client,
        url,
        token,
        session_id: None,
    };
    loop {
        let raw_line = match read_bounded_line(&mut input, max_line_bytes)? {
            LineRead::Eof => break,
            LineRead::TooLong => {
                let _ = writeln!(
                    err_out,
                    "mxtp mcp-stdio: rejected stdin message exceeding {max_line_bytes} bytes"
                );
                write_json_error(
                    &mut output,
                    &Value::Null,
                    -32600,
                    "JSON-RPC message exceeds the maximum allowed line size.",
                )?;
                continue;
            }
            LineRead::Line(bytes) => bytes,
        };
        let Ok(text) = String::from_utf8(raw_line) else {
            let _ = writeln!(err_out, "mxtp mcp-stdio: invalid UTF-8 on stdin");
            write_json_error(&mut output, &Value::Null, -32700, "Invalid UTF-8 on stdin.")?;
            continue;
        };
        let trimmed = text.trim();
        if trimmed.is_empty() {
            continue;
        }
        let Ok(parsed) = serde_json::from_str::<Value>(trimmed) else {
            let _ = writeln!(err_out, "mxtp mcp-stdio: invalid JSON on stdin");
            write_json_error(&mut output, &Value::Null, -32700, "Invalid JSON on stdin.")?;
            continue;
        };
        bridge.forward(trimmed, parsed.get("id"), &mut output, &mut err_out)?;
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
    use std::io::{BufReader, Cursor, Read, Write};
    use std::net::TcpListener;
    use std::sync::{Arc, Mutex};
    use std::thread;

    use super::*;

    const FAKE_TOKEN: &str = "atg_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";

    type SeenRequests = Arc<Mutex<Vec<(String, String)>>>;

    fn mock_method_result(method: &str) -> Option<Value> {
        Some(match method {
            "initialize" => serde_json::json!({
                "protocolVersion": "2025-03-26",
                "capabilities": { "tools": {}, "prompts": {}, "resources": {} },
                "serverInfo": { "name": "mixtape", "version": "0.1.0" },
                "instructions": "Shared Mixtape context."
            }),
            "tools/list" => serde_json::json!({
                "tools": [{ "name": "read_skill", "description": "Read a skill" }]
            }),
            "prompts/list" => serde_json::json!({
                "prompts": [{ "name": "pdf", "description": "Read PDFs" }]
            }),
            "resources/list" => serde_json::json!({
                "resources": [{
                    "uri": "mixtape://instructions/global",
                    "name": "Global Instructions",
                    "mimeType": "text/markdown"
                }]
            }),
            _ => return None,
        })
    }

    fn handle_mock_conn(mut stream: std::net::TcpStream, seen: &SeenRequests) {
        let mut reader = BufReader::new(stream.try_clone().unwrap());
        let mut req_line = String::new();
        if reader.read_line(&mut req_line).unwrap_or(0) == 0 {
            return;
        }
        let mut content_len = 0usize;
        let mut auth_header = String::new();
        let mut session_header = String::new();
        loop {
            let mut h = String::new();
            if reader.read_line(&mut h).unwrap_or(0) == 0 || h.trim().is_empty() {
                break;
            }
            if let Some((k, v)) = h.trim().split_once(':') {
                if k.eq_ignore_ascii_case("content-length") {
                    content_len = v.trim().parse().unwrap_or(0);
                } else if k.eq_ignore_ascii_case("authorization") {
                    auth_header = v.trim().to_owned();
                } else if k.eq_ignore_ascii_case("mcp-session-id") {
                    session_header = v.trim().to_owned();
                }
            }
        }
        let mut body = vec![0u8; content_len];
        if content_len > 0 {
            let _ = reader.read_exact(&mut body);
        }
        let msg: Value = serde_json::from_slice(&body).unwrap_or(Value::Null);
        let method = msg
            .get("method")
            .and_then(Value::as_str)
            .unwrap_or("")
            .to_owned();
        seen.lock().unwrap().push((method.clone(), session_header));

        if auth_header != format!("Bearer {FAKE_TOKEN}") {
            let _ = stream.write_all(
                b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 13\r\nConnection: close\r\n\r\nUnauthorized\n",
            );
            return;
        }
        if method == "notifications/initialized" {
            let _ = stream.write_all(
                b"HTTP/1.1 202 Accepted\r\nContent-Length: 0\r\nConnection: close\r\n\r\n",
            );
            return;
        }
        let Some(result) = mock_method_result(&method) else {
            let _ = stream.write_all(
                b"HTTP/1.1 500 Internal Server Error\r\nContent-Length: 10\r\nConnection: close\r\n\r\nBoom error",
            );
            return;
        };
        let payload = serde_json::json!({
            "jsonrpc": "2.0",
            "id": msg.get("id").cloned().unwrap_or(Value::Null),
            "result": result
        })
        .to_string();
        let extra_hdr = if method == "initialize" {
            "Mcp-Session-Id: sess-42\r\n"
        } else {
            ""
        };
        let resp = format!(
            "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\n{extra_hdr}Content-Length: {}\r\nConnection: close\r\n\r\n{payload}",
            payload.len()
        );
        let _ = stream.write_all(resp.as_bytes());
    }

    fn spawn_mock_mcp_server() -> (String, SeenRequests) {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        let seen: SeenRequests = Arc::new(Mutex::new(Vec::new()));
        let seen_bg = Arc::clone(&seen);
        thread::spawn(move || {
            for stream in listener.incoming().flatten() {
                handle_mock_conn(stream, &seen_bg);
            }
        });
        (format!("http://{addr}/gateway/mixtape"), seen)
    }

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

    #[test]
    fn validates_server_slug_strictly() {
        for ok in ["mixtape", "all", "github", "my-server-2"] {
            assert!(validate_server_name(ok).is_ok(), "{ok}");
        }
        let too_long = "a".repeat(65);
        for bad in [
            "",
            "..",
            "../etc",
            "mixtape/../../secret",
            "a/b",
            "a\\b",
            "Mixtape",
            "a_b",
            "-mixtape",
            "mixtape-",
            "mix--tape",
            "mix tape",
            too_long.as_str(),
        ] {
            assert!(validate_server_name(bad).is_err(), "{bad:?}");
        }
    }

    #[test]
    fn round_trips_initialize_notification_tools_prompts_and_resources() {
        let (url, seen) = spawn_mock_mcp_server();
        let client = http::gateway_client().unwrap();
        let input = concat!(
            "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\"2025-03-26\"}}\n",
            "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n",
            "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/list\"}\n",
            "{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"prompts/list\"}\n",
            "{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"resources/list\"}\n",
        );
        let mut out = Vec::new();
        let mut err = Vec::new();
        proxy_loop_with_err(
            &client,
            &url,
            FAKE_TOKEN,
            Cursor::new(input.as_bytes()),
            &mut out,
            &mut err,
        )
        .unwrap();

        let err_str = String::from_utf8(err).unwrap();
        assert!(err_str.is_empty(), "unexpected stderr: {err_str}");
        assert!(!err_str.contains(FAKE_TOKEN));

        let lines: Vec<Value> = String::from_utf8(out)
            .unwrap()
            .lines()
            .map(|l| serde_json::from_str(l).unwrap())
            .collect();
        // 4 responses (notification 202 Accepted emits nothing to stdout)
        assert_eq!(lines.len(), 4);
        assert_eq!(lines[0]["id"], 1);
        assert_eq!(lines[0]["result"]["serverInfo"]["name"], "mixtape");
        assert!(lines[0]["result"]["capabilities"]["prompts"].is_object());
        assert!(lines[0]["result"]["capabilities"]["resources"].is_object());
        assert_eq!(lines[1]["id"], 2);
        assert_eq!(lines[1]["result"]["tools"][0]["name"], "read_skill");
        assert_eq!(lines[2]["id"], 3);
        assert_eq!(lines[2]["result"]["prompts"][0]["name"], "pdf");
        assert_eq!(lines[3]["id"], 4);
        assert_eq!(
            lines[3]["result"]["resources"][0]["uri"],
            "mixtape://instructions/global"
        );

        // Verify Mcp-Session-Id returned by initialize was propagated to subsequent calls
        let recorded = seen.lock().unwrap();
        assert_eq!(recorded.len(), 5);
        assert_eq!(recorded[0], ("initialize".to_owned(), String::new()));
        assert_eq!(
            recorded[1],
            ("notifications/initialized".to_owned(), "sess-42".to_owned())
        );
        assert_eq!(recorded[2], ("tools/list".to_owned(), "sess-42".to_owned()));
    }

    #[test]
    fn rejects_oversized_line_and_recovers_for_next_request() {
        let (url, _) = spawn_mock_mcp_server();
        let client = http::gateway_client().unwrap();
        // Use a small cap (128 bytes) to exercise exact framing/recovery without huge buffers.
        let oversized = format!(
            "{{\"jsonrpc\":\"2.0\",\"id\":9,\"data\":\"{}\"}}\n",
            "x".repeat(200)
        );
        let valid = "{\"jsonrpc\":\"2.0\",\"id\":10,\"method\":\"tools/list\"}\n";
        let combined = format!("{oversized}{valid}");
        let mut out = Vec::new();
        let mut err = Vec::new();
        proxy_loop_bounded(
            &client,
            &url,
            FAKE_TOKEN,
            Cursor::new(combined.as_bytes()),
            &mut out,
            &mut err,
            128,
        )
        .unwrap();

        let err_str = String::from_utf8(err).unwrap();
        assert!(err_str.contains("exceeding 128 bytes"), "{err_str}");
        let lines: Vec<Value> = String::from_utf8(out)
            .unwrap()
            .lines()
            .map(|l| serde_json::from_str(l).unwrap())
            .collect();
        assert_eq!(lines.len(), 2);
        assert_eq!(lines[0]["error"]["code"], -32600);
        assert_eq!(lines[1]["id"], 10);
        assert_eq!(lines[1]["result"]["tools"][0]["name"], "read_skill");
    }

    #[test]
    fn unreachable_hub_returns_json_rpc_error_without_leaking_token() {
        // Bind and immediately drop to obtain an unused loopback port.
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        drop(listener);
        let url = format!("http://127.0.0.1:{port}/gateway/mixtape");
        let client = http::gateway_client().unwrap();
        let input = "{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"initialize\"}\n";
        let mut out = Vec::new();
        let mut err = Vec::new();
        proxy_loop_with_err(
            &client,
            &url,
            FAKE_TOKEN,
            Cursor::new(input.as_bytes()),
            &mut out,
            &mut err,
        )
        .unwrap();

        let out_str = String::from_utf8(out).unwrap();
        let err_str = String::from_utf8(err).unwrap();
        assert!(!out_str.contains(FAKE_TOKEN));
        assert!(!err_str.contains(FAKE_TOKEN));
        assert!(err_str.contains("gateway unreachable"), "{err_str}");
        let resp: Value = serde_json::from_str(out_str.trim()).unwrap();
        assert_eq!(resp["id"], 7);
        assert_eq!(resp["error"]["code"], -32603);
    }

    #[test]
    fn empty_non_2xx_returns_json_rpc_error_and_truncates_large_error_bodies() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = listener.local_addr().unwrap();
        let handle = std::thread::spawn(move || {
            for (status_line, body) in [
                ("HTTP/1.1 404 Not Found", String::new()),
                ("HTTP/1.1 502 Bad Gateway", "E".repeat(4096)),
            ] {
                let (mut stream, _) = listener.accept().unwrap();
                let mut buf = [0u8; 4096];
                let _ = stream.read(&mut buf);
                let resp = format!(
                    "{status_line}\r\nContent-Type: text/plain\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                    body.len()
                );
                let _ = stream.write_all(resp.as_bytes());
                let _ = stream.flush();
            }
        });

        let url = format!("http://{addr}/gateway/mixtape");
        let client = http::gateway_client().unwrap();
        let input = concat!(
            "{\"jsonrpc\":\"2.0\",\"id\":11,\"method\":\"initialize\"}\n",
            "{\"jsonrpc\":\"2.0\",\"id\":12,\"method\":\"tools/list\"}\n"
        );
        let mut out = Vec::new();
        let mut err = Vec::new();
        proxy_loop_with_err(
            &client,
            &url,
            FAKE_TOKEN,
            Cursor::new(input.as_bytes()),
            &mut out,
            &mut err,
        )
        .unwrap();
        handle.join().unwrap();

        let err_str = String::from_utf8(err).unwrap();
        assert!(!err_str.contains(FAKE_TOKEN));
        assert!(err_str.contains("HTTP 404"), "{err_str}");
        assert!(err_str.contains("HTTP 502"), "{err_str}");

        let lines: Vec<Value> = String::from_utf8(out)
            .unwrap()
            .lines()
            .map(|l| serde_json::from_str(l).unwrap())
            .collect();
        assert_eq!(lines.len(), 2);
        assert_eq!(lines[0]["id"], 11);
        assert_eq!(lines[0]["error"]["code"], -32603);
        assert!(
            lines[0]["error"]["message"]
                .as_str()
                .unwrap()
                .contains("404"),
            "{:?}",
            lines[0]
        );
        assert_eq!(lines[1]["id"], 12);
        assert_eq!(lines[1]["error"]["code"], -32603);
        let msg502 = lines[1]["error"]["message"].as_str().unwrap();
        assert!(
            msg502.len() <= MAX_ERROR_DETAIL_BYTES,
            "len={}",
            msg502.len()
        );
        assert!(msg502.ends_with('…'));
    }

    #[test]
    fn run_stdio_rejects_bad_flags_bad_server_and_unpaired_home() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        assert!(run_stdio(&paths, &["--unknown"]).is_err());
        assert!(run_stdio(&paths, &["--server", "../escape"]).is_err());
        assert!(run_stdio(&paths, &["--server=../escape"]).is_err());
        let err = run_stdio(&paths, &[]).unwrap_err();
        assert!(
            err.contains("not paired") || err.contains("isn't paired"),
            "{err}"
        );
    }
}
