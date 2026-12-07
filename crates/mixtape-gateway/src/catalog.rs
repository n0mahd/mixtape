//! Cached MCP tool catalog, effect badges, and server health checks.
//!
//! Populated passively whenever a `tools/list` response passes through the gateway, and
//! actively when the owner probes a server on `/mcp` or when `/gateway/all` discovers tools.

use std::collections::{BTreeMap, BTreeSet};
use std::sync::{PoisonError, RwLock};

use serde::{Deserialize, Serialize};
use serde_json::Value;

/// Side-effect classification derived from MCP tool annotations.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ToolEffect {
    ReadOnly,
    Mutates,
    Destructive,
    #[default]
    Unknown,
}

impl ToolEffect {
    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::ReadOnly => "read_only",
            Self::Mutates => "mutates",
            Self::Destructive => "destructive",
            Self::Unknown => "unknown",
        }
    }

    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::ReadOnly => "Reads only",
            Self::Mutates => "Makes changes",
            Self::Destructive => "Can delete",
            Self::Unknown => "",
        }
    }

    #[must_use]
    pub const fn is_destructive(self) -> bool {
        matches!(self, Self::Destructive)
    }

    #[must_use]
    pub fn from_tool_json(tool: &Value) -> Self {
        let ann = tool.get("annotations");
        let read_only = ann
            .and_then(|a| a.get("readOnlyHint"))
            .and_then(Value::as_bool);
        let destructive = ann
            .and_then(|a| a.get("destructiveHint"))
            .and_then(Value::as_bool);
        match (read_only, destructive) {
            (Some(true), _) => Self::ReadOnly,
            (_, Some(true)) => Self::Destructive,
            (Some(false), _) => Self::Mutates,
            _ => Self::Unknown,
        }
    }
}

/// One discovered MCP tool from a server's `tools/list` response.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ToolInfo {
    pub server: String,
    pub name: String,
    pub description: String,
    pub input_schema: Value,
    pub effect: ToolEffect,
}

impl ToolInfo {
    /// Callable path used by `/gateway/all` (`<server>.<tool>`).
    #[must_use]
    pub fn path(&self) -> String {
        format!("{}.{}", self.server, self.name)
    }

    /// Short parameter names summary from `input_schema.properties`.
    #[must_use]
    pub fn param_names(&self) -> Vec<String> {
        let Some(props) = self
            .input_schema
            .get("properties")
            .and_then(Value::as_object)
        else {
            return Vec::new();
        };
        let required: BTreeSet<&str> = self
            .input_schema
            .get("required")
            .and_then(Value::as_array)
            .into_iter()
            .flatten()
            .filter_map(Value::as_str)
            .collect();
        let mut names: Vec<String> = props
            .keys()
            .map(|k| {
                if required.contains(k.as_str()) {
                    format!("{k}*")
                } else {
                    k.clone()
                }
            })
            .collect();
        names.sort();
        names
    }
}

/// Live health status from the last probe or `tools/list` observation.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum HealthStatus {
    #[default]
    Unknown,
    Healthy,
    AuthFailed,
    MissingKey,
    OAuthNeeded,
    Unreachable,
}

impl HealthStatus {
    #[must_use]
    pub const fn slug(self) -> &'static str {
        match self {
            Self::Unknown => "unknown",
            Self::Healthy => "healthy",
            Self::AuthFailed => "auth_failed",
            Self::MissingKey => "missing_key",
            Self::OAuthNeeded => "oauth_needed",
            Self::Unreachable => "unreachable",
        }
    }

    #[must_use]
    pub const fn label(self) -> &'static str {
        match self {
            Self::Unknown => "Not checked",
            Self::Healthy => "Healthy",
            Self::AuthFailed => "Auth failed",
            Self::MissingKey => "Secret missing",
            Self::OAuthNeeded => "Sign in needed",
            Self::Unreachable => "Unreachable",
        }
    }
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct ServerHealth {
    pub status: HealthStatus,
    pub checked_at: u64,
    pub tool_count: usize,
    pub error: Option<String>,
}

#[derive(Clone, Debug, Default)]
pub struct CachedServer {
    pub health: ServerHealth,
    pub tools: Vec<ToolInfo>,
}

#[derive(Debug, Default)]
pub struct CatalogCache {
    servers: RwLock<BTreeMap<String, CachedServer>>,
}

impl CatalogCache {
    /// Extracts tool definitions from a JSON-RPC `tools/list` response (JSON or SSE body)
    /// and updates the cache for `server`.
    pub fn record_from_body(
        &self,
        server: &str,
        body: &[u8],
        sse: bool,
        allowed: &dyn Fn(&str) -> bool,
    ) -> usize {
        let Some(value) = extract_json_from_body(body, sse) else {
            return 0;
        };
        self.record_from_value(server, &value, allowed)
    }

    /// Extracts tool definitions from a parsed JSON-RPC `tools/list` value.
    pub fn record_from_value(
        &self,
        server: &str,
        msg: &Value,
        allowed: &dyn Fn(&str) -> bool,
    ) -> usize {
        let Some(arr) = msg
            .get("result")
            .and_then(|r| r.get("tools"))
            .and_then(Value::as_array)
        else {
            return 0;
        };
        let mut tools = Vec::with_capacity(arr.len());
        for t in arr {
            let Some(name) = t.get("name").and_then(Value::as_str) else {
                continue;
            };
            if !allowed(name) {
                continue;
            }
            let description = t
                .get("description")
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            let input_schema = t
                .get("inputSchema")
                .cloned()
                .unwrap_or_else(|| serde_json::json!({ "type": "object", "properties": {} }));
            let effect = ToolEffect::from_tool_json(t);
            tools.push(ToolInfo {
                server: server.to_owned(),
                name: name.to_owned(),
                description,
                input_schema,
                effect,
            });
        }
        let count = tools.len();
        let mut map = self.servers.write().unwrap_or_else(PoisonError::into_inner);
        let entry = map.entry(server.to_owned()).or_default();
        entry.tools = tools;
        entry.health = ServerHealth {
            status: HealthStatus::Healthy,
            checked_at: crate::tokens::now(),
            tool_count: count,
            error: None,
        };
        count
    }

    pub fn record_health(&self, server: &str, status: HealthStatus, error: Option<String>) {
        let mut map = self.servers.write().unwrap_or_else(PoisonError::into_inner);
        let entry = map.entry(server.to_owned()).or_default();
        entry.health = ServerHealth {
            status,
            checked_at: crate::tokens::now(),
            tool_count: entry.tools.len(),
            error,
        };
    }

    pub fn prune(&self, active_servers: &BTreeSet<String>) {
        let mut map = self.servers.write().unwrap_or_else(PoisonError::into_inner);
        map.retain(|k, _| active_servers.contains(k));
    }

    #[must_use]
    pub fn snapshot(&self, server: &str) -> Option<CachedServer> {
        let map = self.servers.read().unwrap_or_else(PoisonError::into_inner);
        map.get(server).cloned()
    }

    #[must_use]
    pub fn all(&self) -> BTreeMap<String, CachedServer> {
        let map = self.servers.read().unwrap_or_else(PoisonError::into_inner);
        map.clone()
    }

    #[must_use]
    pub fn tool_effect(&self, server: &str, tool: &str) -> ToolEffect {
        let map = self.servers.read().unwrap_or_else(PoisonError::into_inner);
        map.get(server)
            .and_then(|s| s.tools.iter().find(|t| t.name == tool))
            .map_or(ToolEffect::Unknown, |t| t.effect)
    }
}

/// Extracts the first JSON-RPC `result` object from either a plain JSON or SSE payload.
#[must_use]
pub fn extract_json_from_body(body: &[u8], sse: bool) -> Option<Value> {
    if !sse {
        return serde_json::from_slice(body).ok();
    }
    let text = String::from_utf8_lossy(body).replace("\r\n", "\n");
    for event in text.split("\n\n") {
        let mut data = Vec::new();
        for line in event.lines() {
            if let Some(d) = line.strip_prefix("data:") {
                data.push(d.strip_prefix(' ').unwrap_or(d));
            }
        }
        if !data.is_empty()
            && let Ok(v) = serde_json::from_str::<Value>(&data.join("\n"))
            && (v.get("result").is_some() || v.get("error").is_some())
        {
            return Some(v);
        }
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parses_tool_effect_annotations_and_caches_tools() {
        let cache = CatalogCache::default();
        let body = serde_json::json!({
            "jsonrpc": "2.0",
            "id": 1,
            "result": {
                "tools": [
                    {
                        "name": "list_issues",
                        "description": "List open issues",
                        "annotations": { "readOnlyHint": true, "destructiveHint": true },
                        "inputSchema": { "type": "object", "properties": { "team": { "type": "string" } }, "required": ["team"] }
                    },
                    {
                        "name": "delete_issue",
                        "description": "Delete an issue",
                        "annotations": { "readOnlyHint": false, "destructiveHint": true }
                    },
                    {
                        "name": "create_issue",
                        "description": "Create an issue",
                        "annotations": { "readOnlyHint": false }
                    },
                    {
                        "name": "secret_tool",
                        "description": "Blocked by allowlist"
                    }
                ]
            }
        });
        let n = cache.record_from_value("linear", &body, &|t| t != "secret_tool");
        assert_eq!(n, 3);
        assert_eq!(
            cache.tool_effect("linear", "list_issues"),
            ToolEffect::ReadOnly
        );
        assert_eq!(
            cache.tool_effect("linear", "delete_issue"),
            ToolEffect::Destructive
        );
        assert_eq!(
            cache.tool_effect("linear", "create_issue"),
            ToolEffect::Mutates
        );
        assert_eq!(
            cache.tool_effect("linear", "secret_tool"),
            ToolEffect::Unknown
        );
        let snap = cache.snapshot("linear").unwrap();
        assert_eq!(snap.health.status, HealthStatus::Healthy);
        assert_eq!(snap.tools[0].param_names(), vec!["team*"]);
    }
}
