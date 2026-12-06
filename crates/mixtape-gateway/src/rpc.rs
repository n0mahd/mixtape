//! The little of JSON-RPC the gateway reads: a message's method and tool name, and the
//! tool list in a `tools/list` result. Everything else passes through untouched, so the
//! gateway works with protocol 2025-11-25 and 2026-07-28 alike.

use serde_json::Value;

/// What one posted message is.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Message {
    pub id: Option<Value>,
    pub method: Option<String>,
    /// For `tools/call`, the tool asked for.
    pub tool: Option<String>,
    /// The message as parsed, written out again: what is checked is exactly what goes on
    /// (a key given twice in the body counts once, as it was read).
    pub canonical: Vec<u8>,
    /// The same message as a value: `canonical` is this written out, so nothing need
    /// parse the body again.
    pub parsed: Value,
}

impl Message {
    #[must_use]
    pub fn is_request(&self) -> bool {
        self.id.is_some() && self.method.is_some()
    }
}

/// Reads one posted message.
///
/// # Errors
/// A sentence when the body isn't one JSON-RPC message (batches were removed from MCP in
/// 2025-06-18 and are refused, so a tool call can't hide inside one), its `method` isn't a
/// string, or a notification carries an `id`.
pub fn read(body: &[u8]) -> Result<Message, &'static str> {
    let v: Value = serde_json::from_slice(body).map_err(|_| "The body isn't JSON.")?;
    let obj = v
        .as_object()
        .ok_or("Send one JSON-RPC message per request; batches aren't supported.")?;
    let method = match obj.get("method") {
        None => None,
        Some(Value::String(m)) => Some(m.clone()),
        Some(_) => return Err("A message's method must be a string."),
    };
    if method
        .as_deref()
        .is_some_and(|m| m.starts_with("notifications/"))
        && obj.contains_key("id")
    {
        return Err("A notification carries no id.");
    }
    let tool = (method.as_deref() == Some("tools/call"))
        .then(|| {
            obj.get("params")
                .and_then(|p| p.get("name"))
                .and_then(Value::as_str)
                .map(str::to_owned)
        })
        .flatten();
    if method.as_deref() == Some("tools/call") && tool.is_none() {
        return Err("tools/call needs params.name.");
    }
    Ok(Message {
        id: obj.get("id").cloned(),
        method,
        tool,
        canonical: serde_json::to_vec(&v).map_err(|_| "The body isn't JSON.")?,
        parsed: v,
    })
}

/// The methods a server with a `tools` list answers through the gateway: the handshake,
/// discovery, pings, notifications, replies to the server, and its allowed tools. Its
/// resources, prompts, completions and anything else are refused, so the list bounds
/// everything an agent can reach on it.
#[must_use]
pub fn scoped_method_allowed(method: Option<&str>) -> bool {
    match method {
        // A reply to a request the server sent.
        None => true,
        Some(m) => {
            matches!(
                m,
                "initialize" | "ping" | "tools/list" | "tools/call" | "server/discover"
            ) || m.starts_with("notifications/")
        }
    }
}

/// A header value as SEP-2243 sends it: plain, or `=?base64?<standard base64>?=`.
fn header_text(v: &axum::http::HeaderValue) -> Option<String> {
    use base64::Engine as _;
    let text = v.to_str().ok()?;
    match text
        .strip_prefix("=?base64?")
        .and_then(|t| t.strip_suffix("?="))
    {
        Some(inner) => String::from_utf8(
            base64::engine::general_purpose::STANDARD
                .decode(inner)
                .ok()?,
        )
        .ok(),
        None => Some(text.to_owned()),
    }
}

/// Whether `Mcp-Method` and, for a tool call, `Mcp-Name` (when sent) say exactly what the
/// body says. Each may appear at most once.
#[must_use]
pub fn headers_agree(headers: &axum::http::HeaderMap, msg: &Message) -> bool {
    let one = |name: &str, want: Option<&str>| {
        let mut all = headers.get_all(name).iter();
        match (all.next(), all.next()) {
            (None, _) => true,
            (Some(v), None) => header_text(v).as_deref() == want,
            (Some(_), Some(_)) => false,
        }
    };
    one("mcp-method", msg.method.as_deref())
        && (msg.tool.is_none() || one("mcp-name", msg.tool.as_deref()))
}

/// A JSON-RPC error answer.
#[must_use]
pub fn error(id: Option<&Value>, code: i64, message: &str) -> Value {
    serde_json::json!({
        "jsonrpc": "2.0",
        "id": id.cloned().unwrap_or(Value::Null),
        "error": { "code": code, "message": message },
    })
}

/// Invalid params, which is what MCP answers for an unknown tool.
pub const INVALID_PARAMS: i64 = -32602;
pub const METHOD_NOT_FOUND: i64 = -32601;
pub const INTERNAL: i64 = -32603;

/// Drops tools `allowed` refuses from a `tools/list` result, in place.
pub fn filter_tools(msg: &mut Value, allowed: &dyn Fn(&str) -> bool) {
    if let Some(tools) = msg
        .get_mut("result")
        .and_then(|r| r.get_mut("tools"))
        .and_then(Value::as_array_mut)
    {
        tools.retain(|t| t.get("name").and_then(Value::as_str).is_some_and(allowed));
    }
}

/// Filters a `tools/list` answer given as JSON or as an SSE stream (`text/event-stream`).
/// Anything it can't read is replaced by an error, never passed on unfiltered.
#[must_use]
pub fn filter_body(body: &[u8], sse: bool, allowed: &dyn Fn(&str) -> bool) -> Vec<u8> {
    if !sse {
        return match serde_json::from_slice::<Value>(body) {
            Ok(mut v) => {
                filter_tools(&mut v, allowed);
                serde_json::to_vec(&v).unwrap_or_default()
            }
            Err(_) => serde_json::to_vec(&error(
                None,
                INTERNAL,
                "The server's tool list wasn't JSON.",
            ))
            .unwrap_or_default(),
        };
    }
    let text = String::from_utf8_lossy(body).replace("\r\n", "\n");
    let mut out = String::with_capacity(text.len());
    for event in text.split("\n\n").filter(|e| !e.trim().is_empty()) {
        let mut data = Vec::new();
        for line in event.lines() {
            if let Some(d) = line.strip_prefix("data:") {
                data.push(d.strip_prefix(' ').unwrap_or(d));
            } else {
                // id:, event:, retry: and comments are kept as they are.
                out.push_str(line);
                out.push('\n');
            }
        }
        if !data.is_empty() {
            let joined = data.join("\n");
            let rewritten = match serde_json::from_str::<Value>(&joined) {
                Ok(mut v) => {
                    filter_tools(&mut v, allowed);
                    serde_json::to_string(&v).unwrap_or_default()
                }
                Err(_) if joined.trim().is_empty() => String::new(),
                Err(_) => serde_json::to_string(&error(
                    None,
                    INTERNAL,
                    "The server's tool list wasn't JSON.",
                ))
                .unwrap_or_default(),
            };
            out.push_str("data: ");
            out.push_str(&rewritten);
            out.push('\n');
        }
        out.push('\n');
    }
    out.into_bytes()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn only_search(t: &str) -> bool {
        t == "search"
    }

    #[test]
    fn a_message_names_its_tool() {
        let m = read(br#"{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search","arguments":{"q":"x"}}}"#).unwrap();
        assert_eq!(m.tool.as_deref(), Some("search"));
        assert!(m.is_request());
        assert!(read(br#"[{"jsonrpc":"2.0","id":1,"method":"tools/call"}]"#).is_err());
        assert!(read(br#"{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{}}"#).is_err());
        assert!(read(b"nope").is_err());
        let n = read(br#"{"jsonrpc":"2.0","method":"notifications/initialized"}"#).unwrap();
        assert!(!n.is_request());
        for bad in [
            &br#"{"jsonrpc":"2.0","id":1,"method":123}"#[..],
            br#"{"jsonrpc":"2.0","id":1,"method":null}"#,
            br#"{"jsonrpc":"2.0","id":1,"method":["tools/call"]}"#,
            br#"{"jsonrpc":"2.0","id":1,"method":"notifications/initialized"}"#,
            br#"{"jsonrpc":"2.0","id":null,"method":"notifications/cancelled"}"#,
        ] {
            assert!(read(bad).is_err(), "{}", String::from_utf8_lossy(bad));
        }
        let reply = read(br#"{"jsonrpc":"2.0","id":3,"result":{}}"#).unwrap();
        assert!(reply.method.is_none() && !reply.is_request());
    }

    #[test]
    fn a_key_given_twice_counts_once_as_read_and_goes_on_as_read() {
        let m = read(br#"{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"delete","name":"search"}}"#).unwrap();
        assert_eq!(m.tool.as_deref(), Some("search"));
        let again: Value = serde_json::from_slice(&m.canonical).unwrap();
        assert_eq!(again["params"]["name"], "search");
        assert_eq!(
            String::from_utf8(m.canonical)
                .unwrap()
                .matches("\"name\"")
                .count(),
            1
        );
    }

    #[test]
    fn a_scoped_server_answers_only_tool_methods() {
        for ok in [
            "initialize",
            "ping",
            "tools/list",
            "tools/call",
            "server/discover",
            "notifications/initialized",
        ] {
            assert!(scoped_method_allowed(Some(ok)), "{ok}");
        }
        for no in [
            "resources/read",
            "resources/list",
            "prompts/get",
            "completion/complete",
            "x-vendor/thing",
            "logging/setLevel",
        ] {
            assert!(!scoped_method_allowed(Some(no)), "{no}");
        }
        assert!(scoped_method_allowed(None));
    }

    #[test]
    fn headers_must_match_the_body() {
        use axum::http::{HeaderMap, HeaderValue};
        let m =
            read(br#"{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search"}}"#)
                .unwrap();
        let mut h = HeaderMap::new();
        assert!(headers_agree(&h, &m));
        h.insert("mcp-method", HeaderValue::from_static("tools/call"));
        h.insert("mcp-name", HeaderValue::from_static("search"));
        assert!(headers_agree(&h, &m));
        h.insert("mcp-name", HeaderValue::from_static("=?base64?c2VhcmNo?="));
        assert!(headers_agree(&h, &m), "base64 form");
        h.insert("mcp-name", HeaderValue::from_static("delete"));
        assert!(!headers_agree(&h, &m));
        h.insert("mcp-name", HeaderValue::from_static("search"));
        h.append("mcp-name", HeaderValue::from_static("search"));
        assert!(!headers_agree(&h, &m), "only one");
        let mut h = HeaderMap::new();
        h.insert("mcp-method", HeaderValue::from_static("tools/list"));
        assert!(!headers_agree(&h, &m));
    }

    #[test]
    fn tool_lists_are_filtered_as_json_and_as_sse() {
        let list =
            r#"{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"search"},{"name":"delete"}]}}"#;
        let out = String::from_utf8(filter_body(list.as_bytes(), false, &only_search)).unwrap();
        assert!(out.contains("search") && !out.contains("delete"));

        let sse = format!("id: 4\nevent: message\ndata: {list}\n\n: keepalive\n\n");
        let out = String::from_utf8(filter_body(sse.as_bytes(), true, &only_search)).unwrap();
        assert!(out.contains("id: 4\n") && out.contains("search") && !out.contains("delete"));

        let bad = filter_body(b"data: {not json\n\n", true, &only_search);
        assert!(String::from_utf8(bad).unwrap().contains("wasn't JSON"));
    }
}
