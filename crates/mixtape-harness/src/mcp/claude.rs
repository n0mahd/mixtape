//! Claude Code: a plugin folder Mixtape owns, `~/.claude/skills/mixtape-mcp/`.
//!
//! Claude Code keeps its user MCP servers in `~/.claude.json`, which it rewrites all the
//! time, so an outside edit there gets lost. It also loads plugins found in place in its
//! skills folder (`~/.claude/skills/<dir>/.claude-plugin/plugin.json`; checked on Claude
//! Code 2.1.332), so Mixtape puts its servers in a plugin of its own: `plugin.json` names it
//! [`CLAUDE_PLUGIN`] and says it is Mixtape's, and `.mcp.json` lists the servers. Claude
//! names their tools `mcp__plugin_mixtape-mcp_<server>__<tool>`.
//!
//! `plugin.json`'s `version` goes up by one whenever `.mcp.json` changes.

use std::collections::BTreeSet;

use serde_json::{Map, Value, json};

use super::{McpEntry, stdio_object};
use crate::FormatError;
use crate::json::encode_pretty;

/// The plugin's name and its folder's name in Claude's skills folder.
pub const CLAUDE_PLUGIN: &str = "mixtape-mcp";
/// The plugin folder, relative to the home.
pub const CLAUDE_PLUGIN_DIR: &str = ".claude/skills/mixtape-mcp";
/// The files the folder holds, relative to it: the manifest first (it marks the folder
/// as Mixtape's, so it is written first and removed last).
pub const PLUGIN_FILES: [&str; 2] = [".claude-plugin/plugin.json", ".mcp.json"];
const DESCRIPTION: &str = "MCP servers from Mixtape";

/// What the plugin folder should become.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ClaudePlugin {
    Unchanged,
    /// Write these files (only the ones that change are `Some`), in [`PLUGIN_FILES`] order.
    Write {
        manifest: Option<Vec<u8>>,
        servers: Option<Vec<u8>>,
    },
    /// Remove the folder: no server is meant for Claude Code.
    Remove,
}

fn parse(bytes: &[u8]) -> Option<Map<String, Value>> {
    match serde_json::from_slice(bytes).ok()? {
        Value::Object(m) => Some(m),
        _ => None,
    }
}

/// Whether a `plugin.json` is the one Mixtape writes (name and description both Mixtape's).
#[must_use]
pub fn is_mixtape_plugin(manifest: &[u8]) -> bool {
    parse(manifest).is_some_and(|m| {
        m.get("name").and_then(Value::as_str) == Some(CLAUDE_PLUGIN)
            && m.get("description").and_then(Value::as_str) == Some(DESCRIPTION)
    })
}

fn version_of(manifest: Option<&[u8]>) -> u64 {
    manifest
        .and_then(parse)
        .and_then(|m| m.get("version").and_then(Value::as_str).map(str::to_owned))
        .and_then(|v| v.split('.').next().and_then(|n| n.parse().ok()))
        .unwrap_or(0)
}

/// The plugin for `servers`, given the folder's current files (`None` where missing).
/// The caller has checked that an existing folder is Mixtape's ([`is_mixtape_plugin`]).
///
/// # Errors
/// Only if JSON can't be written, which doesn't happen for these values.
pub fn claude_plugin(
    manifest: Option<&[u8]>,
    current: Option<&[u8]>,
    servers: &[McpEntry],
) -> Result<ClaudePlugin, FormatError> {
    if servers.is_empty() {
        return Ok(if manifest.is_none() && current.is_none() {
            ClaudePlugin::Unchanged
        } else {
            ClaudePlugin::Remove
        });
    }
    let list: Map<String, Value> = servers
        .iter()
        .map(|s| (s.name.as_str().to_owned(), stdio_object(s, true)))
        .collect();
    let wanted = encode_pretty(&json!({ "mcpServers": list }))?;
    let servers_change = current != Some(wanted.as_slice());
    let version = version_of(manifest)
        .max(1)
        .saturating_add(u64::from(servers_change && manifest.is_some()));
    let wanted_manifest = encode_pretty(&json!({
        "name": CLAUDE_PLUGIN,
        "description": DESCRIPTION,
        "version": format!("{version}.0.0"),
    }))?;
    let manifest_change = manifest != Some(wanted_manifest.as_slice());
    Ok(if servers_change || manifest_change {
        ClaudePlugin::Write {
            manifest: manifest_change.then_some(wanted_manifest),
            servers: servers_change.then_some(wanted),
        }
    } else {
        ClaudePlugin::Unchanged
    })
}

/// The servers listed in a plugin's `.mcp.json`.
pub(super) fn servers(bytes: &[u8]) -> Vec<String> {
    parse(bytes)
        .and_then(|m| m.get("mcpServers").and_then(Value::as_object).cloned())
        .map_or_else(Vec::new, |m| m.keys().cloned().collect())
}

/// The user-scope servers in `~/.claude.json` (its top-level `mcpServers`). Read only:
/// Mixtape never writes that file.
#[must_use]
pub fn claude_user_servers(claude_json: &[u8]) -> BTreeSet<String> {
    servers(claude_json).into_iter().collect()
}
