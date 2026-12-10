//! Pi (`~/.pi/agent/mcp.json`) and Antigravity (`~/.gemini/config/mcp_config.json`):
//! `{"mcpServers": {"<name>": {"command", "args", "env"}}}` in strict JSON.
//!
//! No room for a comment, so Mixtape lists the names it wrote under its own top-level key,
//! [`RECORD`], as the skill switches do for strict JSON files. A name counts as Mixtape's
//! only while it is in that list and its entry is still there; any other entry is the
//! owner's. An empty file (Antigravity makes one) reads as `{}`. The file is never
//! deleted: the harness may expect it, so with nothing left it stays as `{}`.

use std::collections::BTreeSet;

use serde_json::{Map, Value};

use super::{McpEntry, McpRender, shape, stdio_object};
use crate::FormatError;
use crate::json::{finish_keep_empty, parse_object, recorded_names, set_recorded_names};

/// Mixtape's own key: the names of the servers Mixtape wrote.
const RECORD: &str = "mixtape:mcpServers";
const KEY: &str = "mcpServers";

/// Shared strict-JSON `mcpServers` reconciler used by Pi/Antigravity (recorded under
/// `mixtape:mcpServers`) and T3 Code (zero foreign keys, tracked via `Known` fingerprints).
pub(super) fn reconcile_servers(
    current: Option<&[u8]>,
    servers: &[&McpEntry],
    leave: &BTreeSet<String>,
    record_key: Option<&str>,
    is_ours: impl Fn(&str, &Value, &BTreeSet<String>) -> bool,
    adopt_existing: impl Fn(&str, &Value, &McpEntry) -> bool,
    to_value: impl Fn(&McpEntry) -> Value,
) -> Result<McpRender, FormatError> {
    let original = parse_object(current)?;
    let mut doc = original.clone();
    let mut entries = match doc.get(KEY) {
        None => Map::new(),
        Some(Value::Object(m)) => m.clone(),
        Some(_) => return Err(shape(KEY, "an object")),
    };
    let recorded = match record_key {
        Some(rec) => recorded_names(&doc, rec, "a list of server names")?,
        None => BTreeSet::new(),
    };
    let ours: BTreeSet<String> = entries
        .iter()
        .filter(|(k, v)| is_ours(k, v, &recorded))
        .map(|(k, _)| k.clone())
        .collect();
    let had_ours = !ours.is_empty();

    let mut kept = BTreeSet::new();
    for name in &ours {
        if let Some(s) = servers.iter().find(|s| s.name.as_str() == name) {
            let want = to_value(s);
            if entries.get(name) != Some(&want) {
                entries.insert(name.clone(), want);
            }
            kept.insert(name.clone());
        } else if leave.contains(name) {
            kept.insert(name.clone());
        } else {
            entries.shift_remove(name);
        }
    }
    let mut hand_made = Vec::new();
    for s in servers {
        let name = s.name.as_str();
        if ours.contains(name) {
            continue;
        }
        if let Some(existing) = entries.get(name) {
            if adopt_existing(name, existing, s) {
                let want = to_value(s);
                if existing != &want {
                    entries.insert(name.to_owned(), want);
                }
                kept.insert(name.to_owned());
            } else {
                hand_made.push(name.to_owned());
            }
        } else {
            entries.insert(name.to_owned(), to_value(s));
            kept.insert(name.to_owned());
        }
    }

    if !entries.is_empty() || (doc.contains_key(KEY) && !had_ours) {
        doc.insert(KEY.into(), Value::Object(entries));
    } else {
        doc.shift_remove(KEY);
    }
    if let Some(rec) = record_key {
        set_recorded_names(&mut doc, rec, &kept);
    }

    let change = finish_keep_empty(&original, &doc)?;
    Ok(McpRender { change, hand_made })
}

/// Lists the Mixtape-managed server names in a strict-JSON `mcpServers` file.
pub(super) fn managed_servers(
    bytes: &[u8],
    record_key: Option<&str>,
    is_ours: impl Fn(&str, &Value, &BTreeSet<String>) -> bool,
) -> Vec<String> {
    let Ok(doc) = parse_object(Some(bytes)) else {
        return Vec::new();
    };
    let Some(entries) = doc.get(KEY).and_then(Value::as_object) else {
        return Vec::new();
    };
    let recorded = match record_key {
        Some(rec) => recorded_names(&doc, rec, "a list of server names").unwrap_or_default(),
        None => BTreeSet::new(),
    };
    entries
        .iter()
        .filter(|(k, v)| is_ours(k, v, &recorded))
        .map(|(k, _)| k.clone())
        .collect()
}

pub(super) fn render(
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
) -> Result<McpRender, FormatError> {
    let desired: Vec<&McpEntry> = servers.iter().collect();
    reconcile_servers(
        current,
        &desired,
        leave,
        Some(RECORD),
        |name, _, rec| rec.contains(name),
        |_, _, _| false,
        |s| stdio_object(s, false),
    )
}

pub(super) fn managed(bytes: &[u8]) -> Vec<String> {
    managed_servers(bytes, Some(RECORD), |name, _, rec| rec.contains(name))
}
