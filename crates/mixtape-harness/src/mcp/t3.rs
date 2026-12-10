//! T3 Code (`~/.t3/userdata/settings.json`): `mcpServers` entries in T3 Code's own schema:
//!
//! ```json
//! {
//!   "mcpServers": {
//!     "<name>": {
//!       "enabled": true,
//!       "transport": {
//!         "type": "stdio",
//!         "command": "/path/to/bin",
//!         "args": ["..."],
//!         "env": [{ "name": "NAME", "value": "val", "sensitive": false }]
//!       }
//!     }
//!   }
//! }
//! ```
//!
//! T3 Code validates and rewrites `settings.json` with its own schema, so Mixtape NEVER
//! writes any foreign top-level key (such as `"mixtape:mcpServers"`). Instead, ownership is
//! tracked via the client-side [`Known`] fingerprint record (`t3-mcp.json`), matching the
//! same mechanism used for Codex. Every unrelated top-level setting (`favorites`,
//! `providerInstances`, `defaultTheme`, `linkedEnvironmentsEnabled`, etc.) is preserved
//! untouched.

use std::collections::{BTreeMap, BTreeSet};

use serde_json::{Map, Value};

use super::json::{managed_servers, reconcile_servers};
use super::{Known, McpEntry, McpRender, fingerprint};
use crate::FormatError;

/// Renders one stdio [`McpEntry`] in T3 Code's `{ enabled, transport }` shape.
fn t3_object(s: &McpEntry) -> Value {
    let env: Vec<Value> = s
        .env
        .iter()
        .map(|(k, v)| {
            let mut pair = Map::new();
            pair.insert("name".into(), Value::String(k.clone()));
            pair.insert("value".into(), Value::String(v.clone()));
            pair.insert("sensitive".into(), Value::Bool(false));
            Value::Object(pair)
        })
        .collect();
    let mut transport = Map::new();
    transport.insert("type".into(), Value::String("stdio".into()));
    transport.insert("command".into(), Value::String(s.command.clone()));
    transport.insert(
        "args".into(),
        Value::Array(s.args.iter().cloned().map(Value::String).collect()),
    );
    transport.insert("env".into(), Value::Array(env));

    let mut entry = Map::new();
    entry.insert("enabled".into(), Value::Bool(true));
    entry.insert("transport".into(), Value::Object(transport));
    Value::Object(entry)
}

/// Parses one T3 Code `transport.env` item if it carries only fields Mixtape owns.
///
/// Accepts T3 Code's 2-key `{"name", "value"}` and canonical 3-key
/// `{"name", "value", "sensitive": false}` shapes. Rejects `"sensitive": true`,
/// `valueRedacted`, `storedAs`, or any unknown key so owner-customized secret variables
/// stay hand-made. Also accepts legacy 2-key `{"key", "value"}` items (when `"name"` is
/// absent and no extra keys are present) so earlier Mixtape entries tracked in
/// `t3-mcp.json` still match their fingerprint and self-heal in place to `"name"`.
fn parse_env_pair(item: &Value) -> Option<(String, String)> {
    let pair = item.as_object()?;
    if let Some(raw_name) = pair.get("name") {
        let name = raw_name.as_str()?;
        let value = pair.get("value")?.as_str()?;
        match pair.len() {
            2 => Some((name.to_owned(), value.to_owned())),
            3 if pair.get("sensitive").and_then(Value::as_bool) == Some(false) => {
                Some((name.to_owned(), value.to_owned()))
            }
            _ => None,
        }
    } else if pair.len() == 2 {
        let key = pair.get("key")?.as_str()?;
        let value = pair.get("value")?.as_str()?;
        Some((key.to_owned(), value.to_owned()))
    } else {
        None
    }
}

/// Fingerprint of a T3 Code `mcpServers.<name>` entry, matching [`fingerprint`].
///
/// Returns `None` if the entry is disabled, non-stdio, malformed, or carries extra fields
/// Mixtape does not write (meaning the owner customized it).
pub(super) fn fingerprint_of(name: &str, value: &Value) -> Option<String> {
    let obj = value.as_object()?;
    if obj.len() != 2 || !obj.contains_key("enabled") || !obj.contains_key("transport") {
        return None;
    }
    if obj.get("enabled")?.as_bool() != Some(true) {
        return None;
    }
    let transport = obj.get("transport")?.as_object()?;
    if transport
        .keys()
        .any(|k| !matches!(k.as_str(), "type" | "command" | "args" | "env"))
    {
        return None;
    }
    if transport.get("type")?.as_str() != Some("stdio") {
        return None;
    }
    let command = transport.get("command")?.as_str()?.to_owned();
    let args = match transport.get("args") {
        None => Vec::new(),
        Some(Value::Array(arr)) => arr
            .iter()
            .map(|v| v.as_str().map(str::to_owned))
            .collect::<Option<Vec<_>>>()?,
        Some(_) => return None,
    };
    let env = match transport.get("env") {
        None => BTreeMap::new(),
        Some(Value::Array(arr)) => {
            let mut map = BTreeMap::new();
            for item in arr {
                let (k, v) = parse_env_pair(item)?;
                if map.insert(k, v).is_some() {
                    return None;
                }
            }
            map
        }
        Some(_) => return None,
    };
    let slug = mixtape_core::kernel::Slug::new(name).ok()?;
    Some(fingerprint(&McpEntry {
        name: slug,
        command,
        args,
        env,
        gateway: None,
    }))
}

/// Whether `value` under `name` matches a fingerprint in `known`.
pub(super) fn matches_known(name: &str, value: &Value, known: &Known) -> bool {
    known
        .get(name)
        .is_some_and(|fps| fingerprint_of(name, value).is_some_and(|f| fps.contains(&f)))
}

pub(super) fn render(
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
    known: &Known,
) -> Result<McpRender, FormatError> {
    let desired: Vec<&McpEntry> = servers.iter().filter(|s| s.gateway.is_none()).collect();
    reconcile_servers(
        current,
        &desired,
        leave,
        None,
        |name, val, _| matches_known(name, val, known),
        // An already-configured entry semantically identical to what Mixtape wants
        // (for example, an existing `mxtp mcp-proxy mixtape` entry) is adopted cleanly.
        |name, existing, s| {
            fingerprint_of(name, existing).as_deref() == Some(fingerprint(s).as_str())
        },
        t3_object,
    )
}

pub(super) fn managed(bytes: &[u8], known: &Known) -> Vec<String> {
    managed_servers(bytes, None, |name, val, _| matches_known(name, val, known))
}
