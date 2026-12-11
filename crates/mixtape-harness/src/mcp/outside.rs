//! The MCP servers an agent already has in its own config, that Mixtape didn't write: the
//! "Outside Mixtape" list on the hub's MCP page, and what "Bring in" copies into `mcp.toml`.
//!
//! Read only. A server whose config holds a key or token (an env value, a header, a
//! password in its URL, a credential argument; see `mixtape_core::catalog::secret`) is
//! marked [`Found::key_held`] and keeps only its env names: its values never leave this
//! function, so no page, log or report can show them.

use std::collections::BTreeMap;

use mixtape_core::catalog::secret::{
    key_like_name, looks_secret, mask_command, secret_env, secret_in_command, secret_name,
};
use mixtape_core::distribution::{OutsideMcpTransport, command_holds_secret, redact_mcp_url};
use mixtape_core::kernel::HarnessKind;
use serde_json::{Map, Value};
use toml_edit::{DocumentMut, Item};

use crate::jsonc;

/// Where each agent keeps its own MCP servers, relative to the home. Claude Code's user
/// servers are in `~/.claude.json`, which Mixtape only ever reads.
pub const OUTSIDE_FILES: [(HarnessKind, &str); 14] = [
    (HarnessKind::ClaudeCode, ".claude.json"),
    (HarnessKind::ClaudeDesktop, crate::CLAUDE_DESKTOP_MCP_CONFIG),
    (HarnessKind::Codex, ".codex/config.toml"),
    (HarnessKind::OpenCode, ".config/opencode/opencode.jsonc"),
    (HarnessKind::OpenCode, ".config/opencode/opencode.json"),
    (HarnessKind::Pi, ".pi/agent/mcp.json"),
    (HarnessKind::Antigravity, ".gemini/config/mcp_config.json"),
    (HarnessKind::Cursor, ".cursor/mcp.json"),
    (HarnessKind::Gemini, ".gemini/settings.json"),
    (HarnessKind::Copilot, ".copilot/mcp-config.json"),
    (HarnessKind::Amp, ".config/amp/settings.json"),
    (HarnessKind::Muse, ".config/muse/settings.json"),
    (HarnessKind::Grok, ".grok/config.toml"),
    (HarnessKind::T3, ".t3/userdata/settings.json"),
];

/// One server found in an agent's own config.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    pub name: String,
    /// It reaches a URL rather than starting a command (arrives with the gateway).
    pub remote: bool,
    /// Transport (`stdio`, `http`, or `sse`).
    pub transport: OutsideMcpTransport,
    /// Its config holds a key or token: it stays on its machine and keeps no values here.
    pub key_held: bool,
    /// Empty when `key_held` or `remote`.
    pub command: String,
    /// Empty when `key_held` or `remote`.
    pub args: Vec<String>,
    /// Name to value; values are empty when `key_held`.
    pub env: BTreeMap<String, String>,
    /// Sanitized URL for remote servers (userinfo, query, fragment, and secret path
    /// segments stripped); `None` for stdio servers or unreadable URLs.
    pub url: Option<String>,
    /// Env variable or HTTP header KEY NAMES that hold secrets (never values).
    pub secret_keys: Vec<String>,
    /// For display: the command line with any secret argument hidden, or the sanitized URL.
    pub shown: String,
}

fn strings(v: Option<&Value>) -> Vec<String> {
    v.and_then(Value::as_array).map_or_else(Vec::new, |a| {
        a.iter()
            .map(|x| x.as_str().map_or_else(|| x.to_string(), str::to_owned))
            .collect()
    })
}

fn string_map(v: Option<&Value>) -> BTreeMap<String, String> {
    v.and_then(Value::as_object)
        .map_or_else(BTreeMap::new, |o| {
            o.iter()
                .map(|(k, v)| {
                    (
                        k.clone(),
                        v.as_str().map_or_else(|| v.to_string(), str::to_owned),
                    )
                })
                .collect()
        })
}

/// Builds a [`Found`], deciding `key_held` and dropping values when it is.
#[allow(clippy::too_many_arguments)]
fn found(
    name: &str,
    command: String,
    args: Vec<String>,
    env: BTreeMap<String, String>,
    url: Option<&str>,
    headers: &BTreeMap<String, String>,
    needs_token: bool,
    transport_hint: Option<&str>,
    extra_secret_keys: &[String],
) -> Found {
    let url_redacted = url.map(redact_mcp_url);
    let url_has_secret =
        url.is_some_and(looks_secret) || url_redacted.as_ref().is_some_and(|r| r.had_secret);
    let mut secret_keys: Vec<String> = Vec::new();
    for (k, v) in &env {
        if secret_env(k, v) && !key_like_name(k) && !looks_secret(k) {
            secret_keys.push(k.clone());
        }
    }
    for (k, v) in headers {
        if (secret_name(k) || looks_secret(v)) && !key_like_name(k) && !looks_secret(k) {
            secret_keys.push(k.clone());
        }
    }
    for k in extra_secret_keys {
        if !k.is_empty() && !key_like_name(k) && !looks_secret(k) {
            secret_keys.push(k.clone());
        }
    }
    secret_keys.sort();
    secret_keys.dedup();

    let key_held = needs_token
        || looks_secret(&command)
        || command_holds_secret(&command)
        || secret_in_command(Some(&command), &args)
        || args.iter().any(|a| command_holds_secret(a))
        || env.iter().any(|(k, v)| secret_env(k, v))
        || headers
            .iter()
            .any(|(k, v)| secret_name(k) || looks_secret(v))
        || url_has_secret;
    let remote = url.is_some() && command.is_empty();
    let safe_url = if remote {
        url_redacted.and_then(|r| r.url)
    } else {
        None
    };
    let transport = if !remote {
        OutsideMcpTransport::Stdio
    } else if transport_hint.is_some_and(|t| t.eq_ignore_ascii_case("sse"))
        || safe_url.as_deref().is_some_and(|u| u.ends_with("/sse"))
    {
        OutsideMcpTransport::Sse
    } else {
        OutsideMcpTransport::Http
    };
    let shown = if remote {
        safe_url
            .clone()
            .unwrap_or_else(|| "a remote server".to_owned())
    } else if key_held {
        command_only(&command)
    } else {
        std::iter::once(command.clone())
            .chain(mask_command(Some(&command), &args))
            .collect::<Vec<_>>()
            .join(" ")
    };
    if key_held {
        return Found {
            name: name.to_owned(),
            remote,
            transport,
            key_held,
            command: String::new(),
            args: Vec::new(),
            // A name that is itself key-like isn't shown either.
            env: env
                .into_keys()
                .filter(|k| !key_like_name(k))
                .map(|k| (k, String::new()))
                .collect(),
            url: safe_url,
            secret_keys,
            shown,
        };
    }
    Found {
        name: name.to_owned(),
        remote,
        transport,
        key_held,
        command: if remote { String::new() } else { command },
        args: if remote { Vec::new() } else { args },
        env: if remote { BTreeMap::new() } else { env },
        url: safe_url,
        secret_keys,
        shown,
    }
}

/// A key-held server's command, without arguments: arguments may carry the key.
fn command_only(command: &str) -> String {
    if looks_secret(command) {
        return String::new();
    }
    if command_holds_secret(command) {
        let first = command.split_whitespace().next().unwrap_or_default();
        return if first.is_empty() || looks_secret(first) || command_holds_secret(first) {
            String::new()
        } else {
            first.to_owned()
        };
    }
    command.to_owned()
}

/// `{"<name>": {command, args, env, url, headers, type}}` as Claude Code, Pi, Antigravity,
/// Amp and Muse write it.
fn from_json_map(map: &Map<String, Value>, skip: &[String]) -> Vec<Found> {
    map.iter()
        .filter(|(n, _)| !skip.contains(n))
        .filter_map(|(name, v)| {
            let o = v.as_object()?;
            let command = o
                .get("command")
                .and_then(Value::as_str)
                .unwrap_or_default()
                .to_owned();
            let url = o
                .get("url")
                .or_else(|| o.get("serverUrl"))
                .or_else(|| o.get("httpUrl"))
                .and_then(Value::as_str);
            let transport_hint = o
                .get("type")
                .or_else(|| o.get("transport"))
                .and_then(Value::as_str);
            Some(found(
                name,
                command,
                strings(o.get("args")),
                string_map(o.get("env")),
                url,
                &string_map(o.get("headers")),
                false,
                transport_hint,
                &[],
            ))
        })
        .collect()
}

fn parse_json(bytes: &[u8]) -> Option<Map<String, Value>> {
    match serde_json::from_slice(bytes).ok()? {
        Value::Object(m) => Some(m),
        _ => None,
    }
}

fn names_listed(doc: &Map<String, Value>, key: &str) -> Vec<String> {
    strings(doc.get(key))
}

/// The servers in `bytes`, read as `kind`'s file at `file` (one of [`OUTSIDE_FILES`]),
/// leaving out the ones Mixtape wrote. A file that can't be read gives none.
#[must_use]
pub fn outside_servers(kind: HarnessKind, file: &str, bytes: &[u8]) -> Vec<Found> {
    outside_servers_known(kind, file, bytes, &super::Known::new())
}

/// [`outside_servers`], skipping entries matched by `known` (for T3 Code and Codex).
#[must_use]
pub fn outside_servers_known(
    kind: HarnessKind,
    file: &str,
    bytes: &[u8],
    known: &super::Known,
) -> Vec<Found> {
    match kind {
        HarnessKind::Codex | HarnessKind::Grok => toml_servers(bytes, known),
        HarnessKind::OpenCode => opencode_servers(bytes),
        HarnessKind::T3 => t3_servers(bytes, known),
        HarnessKind::ClaudeDesktop => claude_desktop_servers(bytes, known),
        HarnessKind::Amp => parse_json(bytes)
            .and_then(|d| d.get("amp.mcpServers").and_then(Value::as_object).cloned())
            .map_or_else(Vec::new, |m| from_json_map(&m, &[])),
        _ => {
            let Some(doc) = parse_json(bytes) else {
                return Vec::new();
            };
            let skip = if file.ends_with(".claude.json") {
                Vec::new()
            } else {
                names_listed(&doc, "mixtape:mcpServers")
            };
            doc.get("mcpServers")
                .and_then(Value::as_object)
                .map_or_else(Vec::new, |m| from_json_map(m, &skip))
        }
    }
}

/// Claude Desktop's `mcpServers` in `claude_desktop_config.json`, skipping entries
/// matched by `known` fingerprints.
fn claude_desktop_servers(bytes: &[u8], known: &super::Known) -> Vec<Found> {
    let Some(doc) = parse_json(bytes) else {
        return Vec::new();
    };
    let Some(servers) = doc.get("mcpServers").and_then(Value::as_object) else {
        return Vec::new();
    };
    let skip: Vec<String> = servers
        .iter()
        .filter(|(name, v)| super::claude_desktop::matches_known(name, v, known))
        .map(|(name, _)| name.clone())
        .collect();
    from_json_map(servers, &skip)
}

/// T3 Code's `mcpServers` in `~/.t3/userdata/settings.json`:
/// `{ enabled, transport: { type: "stdio", command, args, env: [{ name, value, sensitive? }] } }`.
/// Disabled entries, non-stdio entries, and entries matching `known` are skipped.
fn t3_servers(bytes: &[u8], known: &super::Known) -> Vec<Found> {
    let Some(doc) = parse_json(bytes) else {
        return Vec::new();
    };
    let Some(servers) = doc.get("mcpServers").and_then(Value::as_object) else {
        return Vec::new();
    };
    servers
        .iter()
        .filter(|(name, v)| !super::t3::matches_known(name, v, known))
        .filter_map(|(name, v)| {
            let obj = v.as_object()?;
            if obj.get("enabled").and_then(Value::as_bool) == Some(false) {
                return None;
            }
            let transport = obj.get("transport")?.as_object()?;
            if transport.get("type").and_then(Value::as_str) != Some("stdio") {
                return None;
            }
            let command = transport.get("command")?.as_str()?.to_owned();
            if command.is_empty() {
                return None;
            }
            let args = strings(transport.get("args"));
            let mut needs_token = false;
            let mut sensitive_keys = Vec::new();
            let env =
                transport
                    .get("env")
                    .and_then(Value::as_array)
                    .map_or_else(BTreeMap::new, |arr| {
                        arr.iter()
                            .filter_map(|item| {
                                let pair = item.as_object()?;
                                let is_sensitive = pair.get("sensitive").and_then(Value::as_bool)
                                    == Some(true)
                                    || pair.get("valueRedacted").and_then(Value::as_bool)
                                        == Some(true)
                                    || pair.contains_key("storedAs");
                                let k = pair.get("name")?.as_str()?.to_owned();
                                if is_sensitive {
                                    needs_token = true;
                                    sensitive_keys.push(k.clone());
                                }
                                let v = match pair.get("value") {
                                    None => String::new(),
                                    Some(raw_v) => raw_v
                                        .as_str()
                                        .map_or_else(|| raw_v.to_string(), str::to_owned),
                                };
                                Some((k, v))
                            })
                            .collect()
                    });
            Some(found(
                name,
                command,
                args,
                env,
                None,
                &BTreeMap::new(),
                needs_token,
                Some("stdio"),
                &sensitive_keys,
            ))
        })
        .collect()
}

/// `[mcp_servers.<name>]` tables (Codex, Grok Build), without Mixtape's marked ones.
fn toml_servers(bytes: &[u8], known: &super::Known) -> Vec<Found> {
    let Some(doc) = std::str::from_utf8(bytes)
        .ok()
        .and_then(|t| t.parse::<DocumentMut>().ok())
    else {
        return Vec::new();
    };
    let ours = super::codex::managed_known(bytes, known);
    let Some(table) = doc.get("mcp_servers").and_then(Item::as_table_like) else {
        return Vec::new();
    };
    let s = |i: Option<&Item>| i.and_then(Item::as_str).map(str::to_owned);
    let list = |i: Option<&Item>| -> Vec<String> {
        i.and_then(Item::as_array).map_or_else(Vec::new, |a| {
            a.iter()
                .map(|v| v.as_str().map_or_else(|| v.to_string(), str::to_owned))
                .collect()
        })
    };
    let map = |i: Option<&Item>| -> BTreeMap<String, String> {
        i.and_then(Item::as_table_like)
            .map_or_else(BTreeMap::new, |t| {
                t.iter()
                    .map(|(k, v)| {
                        let v = v
                            .as_str()
                            .map_or_else(|| v.to_string().trim().to_owned(), str::to_owned);
                        (k.to_owned(), v)
                    })
                    .collect()
            })
    };
    table
        .iter()
        .filter(|(name, _)| !ours.iter().any(|o| o == name))
        .filter_map(|(name, item)| {
            let t = item.as_table_like()?;
            let mut headers = map(t.get("http_headers"));
            headers.extend(map(t.get("headers")));
            let mut extra_secret_keys = Vec::new();
            if let Some(var) = s(t.get("bearer_token_env_var")) {
                extra_secret_keys.push(var);
            }
            if t.get("bearer_token").is_some() {
                extra_secret_keys.push("Authorization".to_owned());
            }
            if let Some(env_hdrs) = t.get("env_http_headers").and_then(Item::as_table_like) {
                for (k, _) in env_hdrs.iter() {
                    extra_secret_keys.push(k.to_owned());
                }
            }
            let needs_token = t.get("bearer_token_env_var").is_some()
                || t.get("bearer_token").is_some()
                || t.get("env_http_headers").is_some();
            Some(found(
                name,
                s(t.get("command")).unwrap_or_default(),
                list(t.get("args")),
                map(t.get("env")),
                s(t.get("url")).as_deref(),
                &headers,
                needs_token,
                s(t.get("type")).as_deref(),
                &extra_secret_keys,
            ))
        })
        .collect()
}

/// `"mcp": {"<name>": {type, command: [...], environment, url, headers}}` in an `OpenCode`
/// config (JSONC), without Mixtape's marked entries.
fn opencode_servers(bytes: &[u8]) -> Vec<Found> {
    let Ok(text) = std::str::from_utf8(bytes) else {
        return Vec::new();
    };
    let ours = super::opencode::managed(bytes);
    let Some(doc) = serde_json::from_str::<Value>(&jsonc::strip(text)).ok() else {
        return Vec::new();
    };
    let Some(mcp) = doc.get("mcp").and_then(Value::as_object) else {
        return Vec::new();
    };
    mcp.iter()
        .filter(|(n, _)| !ours.contains(n))
        .filter_map(|(name, v)| {
            let o = v.as_object()?;
            let mut cmd = strings(o.get("command"));
            let command = if cmd.is_empty() {
                String::new()
            } else {
                cmd.remove(0)
            };
            Some(found(
                name,
                command,
                cmd,
                string_map(o.get("environment")),
                o.get("url").and_then(Value::as_str),
                &string_map(o.get("headers")),
                false,
                o.get("type").and_then(Value::as_str),
                &[],
            ))
        })
        .collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    // Every value here is made up; none is a real credential.
    const FAKE: &str = "ghp_000000000000000000000000000000000000";

    #[test]
    fn claude_json_servers_with_and_without_keys() {
        let text = format!(
            r#"{{"numStartups": 1, "mcpServers": {{
  "browser": {{"type": "stdio", "command": "npx", "args": ["@playwright/mcp"], "env": {{"LEVEL": "info"}}}},
  "github": {{"command": "gh-mcp", "env": {{"GITHUB_TOKEN": "{FAKE}"}}}},
  "remote": {{"type": "http", "url": "https://example.invalid/mcp", "headers": {{"Authorization": "Bearer x"}}}}
}}}}"#
        );
        let got = outside_servers(HarnessKind::ClaudeCode, ".claude.json", text.as_bytes());
        assert_eq!(got.len(), 3);
        assert_eq!(got[0].name, "browser");
        assert!(!got[0].key_held && got[0].shown == "npx @playwright/mcp");
        assert_eq!(got[0].env["LEVEL"], "info");
        assert!(got[1].key_held && got[1].env["GITHUB_TOKEN"].is_empty());
        assert!(got[2].remote && got[2].key_held);
        assert!(!format!("{got:?}").contains(FAKE));
    }

    #[test]
    fn a_key_pasted_as_an_env_name_is_held_and_not_kept() {
        let text =
            format!(r#"{{"mcpServers": {{"x": {{"command": "x", "env": {{"{FAKE}": "1"}}}}}}}}"#);
        let got = outside_servers(HarnessKind::ClaudeCode, ".claude.json", text.as_bytes());
        assert!(got[0].key_held && got[0].env.is_empty());
        assert!(!format!("{got:?}").contains(FAKE));
    }

    #[test]
    fn codex_tables_skip_mixtape_marked_ones() {
        let text = format!(
            "[mcp_servers.docs]\ncommand = \"docs-mcp\"\nargs = [\"--api-key\", \"{FAKE}\"]\n\n[mcp_servers.plain]\ncommand = \"plain\"\n\n[mcp_servers.ours] # mixtape:ours\ncommand = \"x\"\n\n[mcp_servers.web]\nurl = \"https://example.invalid\"\nbearer_token_env_var = \"WEB_TOKEN\"\n"
        );
        let got = outside_servers(HarnessKind::Codex, ".codex/config.toml", text.as_bytes());
        let names: Vec<&str> = got.iter().map(|f| f.name.as_str()).collect();
        assert_eq!(names, ["docs", "plain", "web"]);
        assert!(got[0].key_held && got[0].args.is_empty() && got[0].shown == "docs-mcp");
        assert!(!got[1].key_held);
        assert!(got[2].remote && got[2].key_held);
        assert!(!format!("{got:?}").contains(FAKE));
    }

    #[test]
    fn opencode_jsonc_and_strict_json_lists() {
        let text = "{\n  // mine\n  \"mcp\": {\n    \"docs\": {\"type\": \"local\", \"command\": [\"docs-mcp\", \"--stdio\"]},\n    \"ours\": {\"type\":\"local\",\"command\":[\"x\"],\"enabled\":true}, // mixtape:ours\n  },\n}\n";
        let got = outside_servers(HarnessKind::OpenCode, "opencode.jsonc", text.as_bytes());
        assert_eq!(got.len(), 1);
        assert_eq!(
            (got[0].command.as_str(), got[0].args.clone()),
            ("docs-mcp", vec!["--stdio".to_owned()])
        );
        let pi = br#"{"mcpServers": {"a": {"command": "a"}, "b": {"command": "b"}}, "mixtape:mcpServers": ["b"]}"#;
        let got = outside_servers(HarnessKind::Pi, ".pi/agent/mcp.json", pi);
        assert_eq!(got.len(), 1);
        let amp = br#"{"amp.mcpServers": {"x": {"command": "x", "env": {"API_KEY": "v"}}}}"#;
        let got = outside_servers(HarnessKind::Amp, "settings.json", amp);
        assert!(got[0].key_held);
        assert_eq!(outside_servers(HarnessKind::Pi, "x", b"not json").len(), 0);
    }

    #[test]
    fn t3_settings_reads_enabled_stdio_and_skips_known_disabled_and_non_stdio() {
        let text = format!(
            r#"{{
  "defaultTheme": "mixtape-dark",
  "mcpServers": {{
    "local": {{
      "enabled": true,
      "transport": {{
        "type": "stdio",
        "command": "/usr/bin/node",
        "args": ["server.js"],
        "env": [{{"name": "NODE_ENV", "value": "production", "sensitive": false}}]
      }}
    }},
    "secret-srv": {{
      "enabled": true,
      "transport": {{
        "type": "stdio",
        "command": "gh-mcp",
        "args": [],
        "env": [{{"name": "GITHUB_TOKEN", "value": "{FAKE}"}}]
      }}
    }},
    "keychain-srv": {{
      "enabled": true,
      "transport": {{
        "type": "stdio",
        "command": "custom-mcp",
        "args": [],
        "env": [{{
          "name": "CUSTOM_SETTING",
          "value": "",
          "sensitive": true,
          "valueRedacted": true,
          "storedAs": {{"server": "keychain-srv", "variable": "CUSTOM_SETTING"}}
        }}]
      }}
    }},
    "disabled-srv": {{
      "enabled": false,
      "transport": {{ "type": "stdio", "command": "x", "args": [], "env": [] }}
    }},
    "http-srv": {{
      "enabled": true,
      "transport": {{ "type": "http", "url": "https://example.invalid/mcp" }}
    }},
    "managed": {{
      "enabled": true,
      "transport": {{
        "type": "stdio",
        "command": "/home/u/.local/bin/mxtp",
        "args": ["mcp-proxy", "mixtape"],
        "env": [{{"name": "MIXTAPE_ENV", "value": "1", "sensitive": false}}]
      }}
    }}
  }}
}}"#
        );
        let managed_entry = super::super::McpEntry {
            name: mixtape_core::kernel::Slug::new("managed").unwrap(),
            command: "/home/u/.local/bin/mxtp".into(),
            args: vec!["mcp-proxy".into(), "mixtape".into()],
            env: BTreeMap::from([("MIXTAPE_ENV".to_owned(), "1".to_owned())]),
            gateway: None,
        };
        let known: super::super::Known = [(
            "managed".to_owned(),
            std::collections::BTreeSet::from([super::super::fingerprint(&managed_entry)]),
        )]
        .into();

        let got = outside_servers_known(
            HarnessKind::T3,
            ".t3/userdata/settings.json",
            text.as_bytes(),
            &known,
        );
        let names: Vec<&str> = got.iter().map(|f| f.name.as_str()).collect();
        assert_eq!(names, ["local", "secret-srv", "keychain-srv"]);
        assert!(!got[0].key_held);
        assert_eq!(got[0].command, "/usr/bin/node");
        assert_eq!(got[0].args, ["server.js"]);
        assert_eq!(got[0].env["NODE_ENV"], "production");
        assert!(got[1].key_held && got[1].env["GITHUB_TOKEN"].is_empty());
        assert!(got[2].key_held && got[2].env["CUSTOM_SETTING"].is_empty());
        assert!(!format!("{got:?}").contains(FAKE));
    }

    #[test]
    fn claude_desktop_reads_user_servers_and_skips_known_managed_entries() {
        let text = format!(
            r#"{{
  "preferences": {{ "quickEntryShortcut": "off" }},
  "mcpServers": {{
    "mixtape": {{ "command": "/Users/u/.local/bin/mxtp", "args": ["mcp-stdio"] }},
    "sqlite": {{ "command": "sqlite-mcp", "args": ["--db", "a.db"] }},
    "secret-srv": {{ "command": "gh-mcp", "env": {{ "GITHUB_TOKEN": "{FAKE}" }} }}
  }}
}}"#
        );
        let managed = super::super::McpEntry {
            name: mixtape_core::kernel::Slug::new("mixtape").unwrap(),
            command: "/Users/u/.local/bin/mxtp".into(),
            args: vec!["mcp-stdio".into()],
            env: BTreeMap::new(),
            gateway: None,
        };
        let known: super::super::Known = [(
            "mixtape".to_owned(),
            std::collections::BTreeSet::from([super::super::fingerprint(&managed)]),
        )]
        .into();

        let got = outside_servers_known(
            HarnessKind::ClaudeDesktop,
            crate::CLAUDE_DESKTOP_MCP_CONFIG,
            text.as_bytes(),
            &known,
        );
        let names: Vec<&str> = got.iter().map(|f| f.name.as_str()).collect();
        assert_eq!(names, ["sqlite", "secret-srv"]);
        assert!(!got[0].key_held);
        assert!(got[1].key_held && got[1].env["GITHUB_TOKEN"].is_empty());
        assert_eq!(got[1].secret_keys, ["GITHUB_TOKEN"]);
        assert!(!format!("{got:?}").contains(FAKE));
    }

    #[test]
    fn cursor_gemini_and_keyless_remote_urls_are_scanned_and_redacted() {
        let cursor = format!(
            r#"{{"mcpServers": {{
  "docs-remote": {{"type": "http", "url": "https://mcp.example.com/mcp"}},
  "events": {{"type": "sse", "url": "https://events.example.com/sse"}},
  "secret-remote": {{"url": "https://api.example.com/mcp?api_key={FAKE}", "headers": {{"X-Api-Key": "{FAKE}"}}}}
}}}}"#
        );
        let got = outside_servers(HarnessKind::Cursor, ".cursor/mcp.json", cursor.as_bytes());
        assert_eq!(got.len(), 3);
        let by_name = |n: &str| got.iter().find(|f| f.name == n).unwrap();

        let docs = by_name("docs-remote");
        assert!(docs.remote && !docs.key_held);
        assert_eq!(docs.transport, OutsideMcpTransport::Http);
        assert_eq!(docs.url.as_deref(), Some("https://mcp.example.com/mcp"));
        assert_eq!(docs.shown, "https://mcp.example.com/mcp");

        let events = by_name("events");
        assert!(events.remote && !events.key_held);
        assert_eq!(events.transport, OutsideMcpTransport::Sse);
        assert_eq!(
            events.url.as_deref(),
            Some("https://events.example.com/sse")
        );

        let secret = by_name("secret-remote");
        assert!(secret.remote && secret.key_held);
        assert_eq!(secret.url.as_deref(), Some("https://api.example.com/mcp"));
        assert_eq!(secret.secret_keys, ["X-Api-Key"]);
        assert!(!format!("{got:?}").contains(FAKE));

        let gemini = br#"{"mcpServers": {"gdocs": {"httpUrl": "https://gdocs.example.com/mcp"}}}"#;
        let g = outside_servers(HarnessKind::Gemini, ".gemini/settings.json", gemini);
        assert_eq!(g.len(), 1);
        assert!(g[0].remote && !g[0].key_held);
        assert_eq!(g[0].url.as_deref(), Some("https://gdocs.example.com/mcp"));
    }

    #[test]
    fn shell_wrapped_args_and_multiword_command_flag_secrets_are_flagged_and_redacted() {
        let text = r#"{"mcpServers": {
  "wrapped": {"command": "sh", "args": ["-c", "my-mcp --token hunter2pass"]},
  "multiword": {"command": "gh-mcp --token hunter2pass", "args": []}
}}"#;
        let got = outside_servers(HarnessKind::ClaudeCode, ".claude.json", text.as_bytes());
        assert_eq!(got.len(), 2);

        let wrapped = got.iter().find(|f| f.name == "wrapped").unwrap();
        assert!(wrapped.key_held);
        assert!(wrapped.command.is_empty() && wrapped.args.is_empty());
        assert_eq!(wrapped.shown, "sh");

        let multiword = got.iter().find(|f| f.name == "multiword").unwrap();
        assert!(multiword.key_held);
        assert!(multiword.command.is_empty() && multiword.args.is_empty());
        assert_eq!(multiword.shown, "gh-mcp");

        assert!(
            !format!("{got:?}").contains("hunter2pass"),
            "leaked secret in {got:?}"
        );
    }
}
