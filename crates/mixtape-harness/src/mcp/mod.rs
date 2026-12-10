//! MCP configs: Mixtape's local (stdio) servers rendered into each harness's own MCP file.
//!
//! Pure, like `hooks` and `switches`: current bytes plus the desired servers give a
//! [`Change`]. Only entries Mixtape wrote are touched; an entry of the owner's with the
//! same name as one of Mixtape's is left as it is and named in [`McpRender::hand_made`], so
//! mxtp can report it. Running a format on its own output gives [`Change::Unchanged`].
//!
//! - Claude Code: Mixtape doesn't edit `~/.claude.json` (Claude rewrites it all the time).
//!   It owns a plugin folder in Claude's skills folder, [`CLAUDE_PLUGIN_DIR`], holding
//!   `.claude-plugin/plugin.json` and `.mcp.json` ([`claude_plugin`]).
//! - Codex: `[mcp_servers.<name>]` tables in `~/.codex/config.toml`, the header line
//!   ending `# mixtape:<name>` ([`codex`]).
//! - `OpenCode`: `mcp.<name>` in `~/.config/opencode/opencode.jsonc`, the entry ending with
//!   the comment `// mixtape:<name>`.
//! - Pi (`~/.pi/agent/mcp.json`) and Antigravity (`~/.gemini/config/mcp_config.json`):
//!   `mcpServers.<name>` in strict JSON; Mixtape lists its names under `mixtape:mcpServers`.
//! - T3 Code (`~/.t3/userdata/settings.json`): `mcpServers.<name>` in T3 Code's
//!   `{enabled, transport}` JSON shape with zero foreign keys, tracked via [`Known`].
//! - Claude Desktop (`~/Library/Application Support/Claude/claude_desktop_config.json` on
//!   macOS, `~/.config/Claude/claude_desktop_config.json` on Linux): `mcpServers.<name>` in
//!   strict JSON with zero foreign keys, tracked via [`Known`].
//!
//! Every format takes `leave`: names Mixtape may have written before whose definition is
//! broken now. Their entries stay as they are instead of being removed.

mod claude;
mod claude_desktop;
mod codex;
mod json;
mod opencode;
mod outside;
mod t3;

use std::collections::{BTreeMap, BTreeSet};

use mixtape_core::kernel::{HarnessKind, Slug};

use crate::{Change, FormatError};

pub use claude::{
    CLAUDE_PLUGIN, CLAUDE_PLUGIN_DIR, ClaudePlugin, PLUGIN_FILES, claude_plugin,
    claude_user_servers, is_mixtape_plugin,
};
pub use outside::{Found, OUTSIDE_FILES, outside_servers, outside_servers_known};

/// One server, resolved for this login: `~` is already expanded.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct McpEntry {
    pub name: Slug,
    pub command: String,
    pub args: Vec<String>,
    pub env: BTreeMap<String, String>,
    /// Set for a hub or remote server: the agent reaches it over HTTP through the hub's
    /// gateway, and `command`, `args` and `env` are empty.
    pub gateway: Option<GatewayRef>,
}

impl McpEntry {
    /// A gateway-served MCP server entry (URL + token file reference).
    #[must_use]
    pub const fn gateway(name: Slug, gateway: GatewayRef) -> Self {
        Self {
            name,
            command: String::new(),
            args: Vec::new(),
            env: BTreeMap::new(),
            gateway: Some(gateway),
        }
    }

    /// The built-in Core Mixtape MCP server entry (`<hub>/gateway/mixtape`).
    ///
    /// # Panics
    /// Never panics because [`mixtape_core::catalog::mcp::BUILTIN_SERVER`] is a valid slug.
    #[must_use]
    pub fn builtin_mixtape(gateway: GatewayRef) -> Self {
        let name = Slug::new(mixtape_core::catalog::mcp::BUILTIN_SERVER)
            .expect("built-in server name is a valid slug");
        Self::gateway(name, gateway)
    }
}

/// How an agent reaches one server through the hub's gateway: its URL, and the files
/// mxtp keeps this machine's gateway token in (0600). Each agent is pointed at the file
/// in the form it reads: Claude Code runs `headersHelper` (`cat` of a JSON headers file),
/// `OpenCode` fills `{file:<token>}` in, Pi runs a header value that starts with `!`. The
/// token itself is never written into an agent's config.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct GatewayRef {
    pub url: String,
    /// The bare token.
    pub token_file: String,
    /// `Bearer <token>`.
    pub auth_file: String,
    /// `{"Authorization": "Bearer <token>"}`.
    pub headers_file: String,
}

/// The agents that can read a gateway token from a file. Codex and Antigravity take one
/// only inline or from their environment, so they get no gateway servers.
#[must_use]
pub const fn reads_token_file(kind: HarnessKind) -> bool {
    matches!(
        kind,
        HarnessKind::ClaudeCode | HarnessKind::OpenCode | HarnessKind::Pi
    )
}

/// A path as one single-quoted shell word.
fn shell_word(path: &str) -> String {
    format!("'{}'", path.replace('\'', "'\\''"))
}

/// What rendering one MCP file gave.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct McpRender {
    pub change: Change,
    /// Desired names the owner already has an entry for; left alone.
    pub hand_made: Vec<String>,
}

/// What mxtp remembers of the Codex servers it wrote: name → fingerprints of what it
/// wrote ([`fingerprint`]). Codex drops Mixtape's comment marks when it rewrites its file.
pub type Known = BTreeMap<String, BTreeSet<String>>;

/// The command, arguments and env of a server (or its gateway URL), as one string to
/// compare by.
#[must_use]
pub fn fingerprint(s: &McpEntry) -> String {
    match &s.gateway {
        None => serde_json::json!([s.command, s.args, s.env]).to_string(),
        Some(g) => serde_json::json!(["gateway", g.url]).to_string(),
    }
}

/// The file (or, for Claude Code, folder) under the home where `kind`'s Mixtape servers go.
#[must_use]
pub const fn mcp_config(kind: HarnessKind) -> Option<&'static str> {
    match kind {
        HarnessKind::ClaudeCode => Some(CLAUDE_PLUGIN_DIR),
        HarnessKind::ClaudeDesktop => Some(crate::CLAUDE_DESKTOP_MCP_CONFIG),
        HarnessKind::Codex => Some(".codex/config.toml"),
        HarnessKind::OpenCode => Some(".config/opencode/opencode.jsonc"),
        HarnessKind::Pi => Some(".pi/agent/mcp.json"),
        HarnessKind::Antigravity => Some(".gemini/config/mcp_config.json"),
        HarnessKind::T3 => Some(".t3/userdata/settings.json"),
        _ => None,
    }
}

/// Renders one MCP file for `kind` (any harness but Claude Code, which has
/// [`claude_plugin`]).
///
/// # Errors
/// The current file can't be parsed or holds the MCP key in a shape Mixtape doesn't edit.
pub fn render_mcp(
    kind: HarnessKind,
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
) -> Result<McpRender, FormatError> {
    render_mcp_known(kind, current, servers, leave, &Known::new())
}

/// [`render_mcp`] with what mxtp remembers of the Codex servers it wrote, for a Codex file
/// that Codex rewrote itself.
///
/// # Errors
/// As [`render_mcp`].
pub fn render_mcp_known(
    kind: HarnessKind,
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
    known: &Known,
) -> Result<McpRender, FormatError> {
    match kind {
        HarnessKind::ClaudeDesktop => claude_desktop::render(current, servers, leave, known),
        HarnessKind::Codex => codex::render(current, servers, leave, known),
        HarnessKind::OpenCode => opencode::render(current, servers, leave),
        HarnessKind::Pi | HarnessKind::Antigravity => json::render(current, servers, leave),
        HarnessKind::T3 => t3::render(current, servers, leave, known),
        _ => Ok(McpRender {
            change: Change::Unchanged,
            hand_made: Vec::new(),
        }),
    }
}

/// The names of the servers Mixtape wrote in `kind`'s MCP file (for Claude Code, its
/// plugin's `.mcp.json`), for the report. Unreadable files count as none.
#[must_use]
pub fn managed_servers(kind: HarnessKind, bytes: &[u8]) -> Vec<String> {
    managed_servers_known(kind, bytes, &Known::new())
}

/// [`managed_servers`], using `known` for harnesses whose config carries no inline marker
/// (T3 Code, and Codex when Codex has dropped comment marks).
#[must_use]
pub fn managed_servers_known(kind: HarnessKind, bytes: &[u8], known: &Known) -> Vec<String> {
    match kind {
        HarnessKind::ClaudeCode => claude::servers(bytes),
        HarnessKind::ClaudeDesktop => claude_desktop::managed(bytes, known),
        HarnessKind::Codex => codex::managed_known(bytes, known),
        HarnessKind::OpenCode => opencode::managed(bytes),
        HarnessKind::Pi | HarnessKind::Antigravity => json::managed(bytes),
        HarnessKind::T3 => t3::managed(bytes, known),
        _ => Vec::new(),
    }
}

/// Names under `mcp` in an `OpenCode` config the owner keeps (`opencode.json`), read
/// only, so a server set up there by hand is reported as a duplicate.
#[must_use]
pub fn opencode_servers(bytes: &[u8]) -> Vec<String> {
    opencode::all(bytes)
}

/// The JSON object a server becomes in the `mcpServers`-shaped formats: `with_type` is
/// Claude Code's plugin, without it Pi's file (Antigravity's never holds gateway servers).
fn stdio_object(s: &McpEntry, with_type: bool) -> serde_json::Value {
    if let Some(g) = &s.gateway {
        return if with_type {
            serde_json::json!({
                "type": "http",
                "url": g.url,
                "headersHelper": format!("cat {}", shell_word(&g.headers_file)),
            })
        } else {
            serde_json::json!({
                "url": g.url,
                "headers": { "Authorization": format!("!cat {}", shell_word(&g.auth_file)) },
            })
        };
    }
    let mut o = serde_json::Map::new();
    if with_type {
        o.insert("type".into(), "stdio".into());
    }
    o.insert("command".into(), s.command.clone().into());
    o.insert(
        "args".into(),
        s.args
            .iter()
            .cloned()
            .map(serde_json::Value::from)
            .collect(),
    );
    if !s.env.is_empty() {
        let env = s
            .env
            .iter()
            .map(|(k, v)| (k.clone(), serde_json::Value::from(v.as_str())))
            .collect();
        o.insert("env".into(), serde_json::Value::Object(env));
    }
    serde_json::Value::Object(o)
}

fn shape(at: &str, expected: &'static str) -> FormatError {
    FormatError::UnexpectedShape {
        at: at.to_owned(),
        expected,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn mcp_paths_stay_inside_and_are_in_the_facts_table() {
        let doc = include_str!("../../HARNESSES.md");
        for kind in HarnessKind::ALL {
            if let Some(p) = mcp_config(kind) {
                assert!(!p.starts_with('/') && !p.split('/').any(|s| s == ".."));
                assert!(doc.contains(&format!("`{p}`")), "HARNESSES.md lacks {p}");
            }
        }
    }
}
