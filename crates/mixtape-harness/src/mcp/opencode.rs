//! `OpenCode`: `"mcp": {"<name>": {"type": "local", "command": [...], "environment": {...},
//! "enabled": true}}` in `~/.config/opencode/opencode.jsonc`.
//!
//! Only the `.jsonc` file is written: `OpenCode` rewrites a global `opencode.json` with
//! `JSON.stringify` when it saves settings, which would drop Mixtape's marks. Edited in
//! place with [`crate::jsonc`], so the owner's comments stay; each Mixtape entry is one line
//! ending with the comment `// mixtape:<name>`, as the skill switches mark theirs. A file
//! Mixtape creates starts with [`SKELETON`] and goes again once only that is left.

use std::collections::BTreeSet;

use serde_json::{Map, Value as Json};

use super::McpEntry;
use super::McpRender;
use crate::jsonc::{
    self, Member, NewMember, Object, append_at_object_path, child_object, load_or_skeleton,
    mixtape_note, prune_empty_path, quoted, root_object,
};
use crate::switches::OPENCODE_SKELETON;
use crate::{Change, FormatError};

/// What a file Mixtape creates holds before any entry.
const SKELETON: &str = "// Mixtape made this file for the OpenCode settings it manages, \
and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\"\n}\n";

const KEY: &str = "mcp";

/// The member's text Mixtape writes for `s`: one line.
fn body(s: &McpEntry) -> String {
    if let Some(g) = &s.gateway {
        let o = serde_json::json!({
            "type": "remote",
            "url": g.url,
            "headers": { "Authorization": format!("Bearer {{file:{}}}", g.token_file) },
            "enabled": true,
        });
        return format!("{}: {o}", quoted(s.name.as_str()));
    }
    let mut o = Map::new();
    o.insert("type".into(), "local".into());
    let command: Vec<Json> = std::iter::once(&s.command)
        .chain(&s.args)
        .map(|a| Json::from(a.as_str()))
        .collect();
    o.insert("command".into(), Json::Array(command));
    if !s.env.is_empty() {
        let env = s
            .env
            .iter()
            .map(|(k, v)| (k.clone(), Json::from(v.as_str())))
            .collect();
        o.insert("environment".into(), Json::Object(env));
    }
    o.insert("enabled".into(), true.into());
    format!("{}: {}", quoted(s.name.as_str()), Json::Object(o))
}

fn is_ours(text: &str, m: &Member) -> bool {
    m.value.as_object().is_some() && m.note(text) == Some(mixtape_note(&m.key).as_str())
}

fn mcp_of(parsed: &jsonc::Value) -> Result<Option<(usize, &Object)>, FormatError> {
    child_object(root_object(parsed)?, KEY, KEY)
}

/// Removes the first Mixtape entry that shouldn't stay as it is. False when there is none.
fn remove_one(
    text: &mut String,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
) -> Result<bool, FormatError> {
    let parsed = jsonc::parse(text)?;
    let Some((_, mcp)) = mcp_of(&parsed)? else {
        return Ok(false);
    };
    let mut seen = BTreeSet::new();
    let stale = mcp.members.iter().position(|m| {
        if !is_ours(text, m) {
            return false;
        }
        let first = seen.insert(m.key.as_str());
        match servers.iter().find(|s| s.name.as_str() == m.key) {
            Some(s) => !first || text[m.start..m.value.end] != body(s),
            None => !first || !leave.contains(&m.key),
        }
    });
    match stale {
        Some(i) => {
            *text = jsonc::remove_member(text, mcp, i);
            Ok(true)
        }
        None => Ok(false),
    }
}

pub(super) fn render(
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
) -> Result<McpRender, FormatError> {
    let original = load_or_skeleton(current, SKELETON)?;
    let mut text = original.clone();
    let mut removed = false;
    while remove_one(&mut text, servers, leave)? {
        removed = true;
    }
    if removed {
        prune_empty_path(&mut text, &[KEY])?;
    }

    let parsed = jsonc::parse(&text)?;
    let mcp = mcp_of(&parsed)?;
    let mut hand_made = Vec::new();
    let mut missing = Vec::new();
    for s in servers {
        match mcp.and_then(|(_, o)| o.get(s.name.as_str())) {
            Some(m) if is_ours(&text, m) => {}
            Some(_) => hand_made.push(s.name.as_str().to_owned()),
            None => missing.push(NewMember {
                body: body(s),
                note: Some(mixtape_note(s.name.as_str())),
            }),
        }
    }
    if !missing.is_empty() {
        text = append_at_object_path(&text, &[KEY], &missing)?;
    }

    let change = if text == original {
        Change::Unchanged
    } else if text == SKELETON || text == OPENCODE_SKELETON {
        Change::Remove
    } else {
        Change::Write(text.into_bytes())
    };
    Ok(McpRender { change, hand_made })
}

fn names(bytes: &[u8], only_ours: bool) -> Vec<String> {
    let Ok(text) = std::str::from_utf8(bytes) else {
        return Vec::new();
    };
    let Ok(parsed) = jsonc::parse(text) else {
        return Vec::new();
    };
    let Ok(Some((_, mcp))) = mcp_of(&parsed) else {
        return Vec::new();
    };
    mcp.members
        .iter()
        .filter(|m| !only_ours || is_ours(text, m))
        .map(|m| m.key.clone())
        .collect()
}

pub(super) fn managed(bytes: &[u8]) -> Vec<String> {
    names(bytes, true)
}

pub(super) fn all(bytes: &[u8]) -> Vec<String> {
    names(bytes, false)
}
