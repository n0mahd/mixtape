//! Claude Desktop (`~/Library/Application Support/Claude/claude_desktop_config.json` on
//! macOS, `~/.config/Claude/claude_desktop_config.json` on Linux):
//!
//! ```json
//! {
//!   "mcpServers": {
//!     "<name>": {
//!       "command": "/path/to/bin",
//!       "args": ["..."],
//!       "env": { "KEY": "value" }
//!     }
//!   }
//! }
//! ```
//!
//! Claude Desktop reads and rewrites `claude_desktop_config.json` itself (alongside user
//! settings such as `preferences` or `globalShortcut`), so Mixtape writes ZERO foreign
//! top-level keys there. Ownership of Mixtape-managed entries inside `mcpServers` is
//! tracked via the client-side [`Known`] fingerprint record (`claude-desktop-mcp.json`),
//! preserving 100% of user-owned servers and unrelated top-level keys.

use std::collections::{BTreeMap, BTreeSet};

use serde_json::Value;

use super::json::{managed_servers, reconcile_servers};
use super::{Known, McpEntry, McpRender, fingerprint, stdio_object};
use crate::FormatError;

/// Fingerprint of a Claude Desktop `mcpServers.<name>` stdio entry, matching [`fingerprint`].
///
/// Returns `None` if the entry carries extra/unknown keys or non-string fields (meaning
/// the owner customized it or it isn't a plain stdio entry Mixtape owns).
pub(super) fn fingerprint_of(name: &str, value: &Value) -> Option<String> {
    let obj = value.as_object()?;
    if obj
        .keys()
        .any(|k| !matches!(k.as_str(), "command" | "args" | "env"))
    {
        return None;
    }
    let command = obj.get("command")?.as_str()?.to_owned();
    let args = match obj.get("args") {
        None => Vec::new(),
        Some(Value::Array(arr)) => arr
            .iter()
            .map(|v| v.as_str().map(str::to_owned))
            .collect::<Option<Vec<_>>>()?,
        Some(_) => return None,
    };
    let env = match obj.get("env") {
        None => BTreeMap::new(),
        Some(Value::Object(map)) => map
            .iter()
            .map(|(k, v)| Some((k.clone(), v.as_str()?.to_owned())))
            .collect::<Option<BTreeMap<_, _>>>()?,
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
        // Adopt an existing entry cleanly when it is semantically identical to what
        // Mixtape wants (for example, a pre-configured `mxtp mcp-stdio` entry).
        |name, existing, s| {
            fingerprint_of(name, existing).as_deref() == Some(fingerprint(s).as_str())
        },
        |s| stdio_object(s, false),
    )
}

pub(super) fn managed(bytes: &[u8], known: &Known) -> Vec<String> {
    managed_servers(bytes, None, |name, val, _| matches_known(name, val, known))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::Change;
    use mixtape_core::kernel::Slug;

    fn entry(name: &str, command: &str, args: &[&str], env: &[(&str, &str)]) -> McpEntry {
        McpEntry {
            name: Slug::new(name).unwrap(),
            command: command.to_owned(),
            args: args.iter().map(|s| (*s).to_owned()).collect(),
            env: env
                .iter()
                .map(|(k, v)| ((*k).to_owned(), (*v).to_owned()))
                .collect(),
            gateway: None,
        }
    }

    fn know(entries: &[&McpEntry]) -> Known {
        entries
            .iter()
            .map(|e| (e.name.to_string(), BTreeSet::from([fingerprint(e)])))
            .collect()
    }

    #[test]
    fn preserves_user_servers_and_top_level_keys_with_zero_foreign_keys() {
        let current = br#"{
  "preferences": { "quickEntryShortcut": "off" },
  "mcpServers": {
    "user-sqlite": {
      "command": "/usr/local/bin/sqlite-mcp",
      "args": ["--db", "/tmp/a.db"]
    }
  }
}"#;
        let mixtape = entry("mixtape", "/Users/u/.local/bin/mxtp", &["mcp-stdio"], &[]);
        let local = entry(
            "notes",
            "/Users/u/.local/bin/notes-mcp",
            &["--stdio"],
            &[("LOG_LEVEL", "info")],
        );
        let out = render(
            Some(current),
            &[mixtape.clone(), local.clone()],
            &BTreeSet::new(),
            &Known::new(),
        )
        .unwrap();
        assert_eq!(out.hand_made, Vec::<String>::new());
        let Change::Write(bytes) = out.change else {
            panic!("expected Write");
        };
        let doc: Value = serde_json::from_slice(&bytes).unwrap();
        // Zero foreign keys
        assert!(doc.get("mixtape:mcpServers").is_none());
        // Top-level preferences and user-owned server preserved 100%
        assert_eq!(doc["preferences"]["quickEntryShortcut"], "off");
        assert_eq!(
            doc["mcpServers"]["user-sqlite"]["command"],
            "/usr/local/bin/sqlite-mcp"
        );
        // Mixtape entries written cleanly
        assert_eq!(
            doc["mcpServers"]["mixtape"],
            serde_json::json!({
                "command": "/Users/u/.local/bin/mxtp",
                "args": ["mcp-stdio"]
            })
        );
        assert_eq!(
            doc["mcpServers"]["notes"],
            serde_json::json!({
                "command": "/Users/u/.local/bin/notes-mcp",
                "args": ["--stdio"],
                "env": { "LOG_LEVEL": "info" }
            })
        );

        let known = know(&[&mixtape, &local]);
        assert_eq!(managed(&bytes, &known), vec!["mixtape", "notes"]);

        // Re-rendering with known produces Unchanged
        let again = render(
            Some(&bytes),
            &[mixtape.clone(), local.clone()],
            &BTreeSet::new(),
            &known,
        )
        .unwrap();
        assert_eq!(again.change, Change::Unchanged);

        // Removing `notes` leaves `user-sqlite`, `preferences`, and `mixtape` intact
        let removed = render(Some(&bytes), &[mixtape], &BTreeSet::new(), &known).unwrap();
        let Change::Write(after_rm) = removed.change else {
            panic!("expected Write after removal");
        };
        let after_doc: Value = serde_json::from_slice(&after_rm).unwrap();
        assert!(after_doc["mcpServers"].get("notes").is_none());
        assert!(after_doc["mcpServers"].get("mixtape").is_some());
        assert!(after_doc["mcpServers"].get("user-sqlite").is_some());
        assert_eq!(after_doc["preferences"]["quickEntryShortcut"], "off");
    }

    #[test]
    fn respects_hand_made_conflict_and_adopts_identical_entry() {
        let current = br#"{
  "mcpServers": {
    "mixtape": { "command": "/Users/u/.local/bin/mxtp", "args": ["mcp-stdio"] },
    "notes": { "command": "/custom/notes", "args": [] }
  }
}"#;
        let mixtape = entry("mixtape", "/Users/u/.local/bin/mxtp", &["mcp-stdio"], &[]);
        let notes = entry("notes", "/other/notes", &["--mcp"], &[]);
        let out = render(
            Some(current),
            &[mixtape, notes],
            &BTreeSet::new(),
            &Known::new(),
        )
        .unwrap();
        assert_eq!(out.hand_made, vec!["notes"]);
        // Identical mixtape entry is adopted with no rewrite needed
        assert_eq!(out.change, Change::Unchanged);
    }
}
