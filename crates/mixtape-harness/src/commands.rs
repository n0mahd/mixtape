//! Slash commands and subagents: reading the store's format (Claude Code's) and writing
//! each other agent's own. Where the facts come from is in `HARNESSES.md`.
//!
//! Mixtape keeps a command at `<knowledge>/commands/<name>.md` and a subagent at
//! `<knowledge>/agents/<name>.md`, both as Claude Code writes them. A folder that reads
//! that format gets a link to the store file ([`Rendered::Store`]); for the others this
//! module renders the agent's own file, keeping only what carries over exactly, and says
//! why when nothing can ([`Rendered::Skip`]).

use std::collections::BTreeMap;

use mixtape_core::catalog::{DefKind, Definition, split_frontmatter};
use serde_yaml_ng::Value;

/// How a folder of commands or subagents is written.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum Format {
    /// Claude Code's `<name>.md`, which Grok Build reads too, and Pi for commands. The
    /// store file is linked as it is.
    Claude,
    /// `OpenCode`'s `<name>.md`, with its own frontmatter fields.
    OpenCode,
    /// Codex's `<name>.toml` agent role.
    Codex,
}

impl Format {
    /// The name of a definition's entry in a folder of this format.
    #[must_use]
    pub fn entry_name(self, name: &str) -> String {
        match self {
            Self::Codex => format!("{name}.toml"),
            Self::Claude | Self::OpenCode => format!("{name}.md"),
        }
    }

    /// The folder under mxtp's own copies that holds this format's rendered files.
    #[must_use]
    pub const fn id(self) -> &'static str {
        match self {
            Self::Claude => "claude",
            Self::OpenCode => "opencode",
            Self::Codex => "codex",
        }
    }
}

/// The format of a home folder of slash commands (one of the layouts' `command_dirs`).
#[must_use]
pub fn command_format(dir: &str) -> Option<Format> {
    match dir {
        // Pi reads Claude's file as it is: `description`, `argument-hint` and `$N` /
        // `$ARGUMENTS` are its own, and it ignores the other keys (checked on 1.7.0).
        ".claude/commands" | ".grok/commands" | ".agents/commands" | ".cursor/commands"
        | ".pi/agent/prompts" => Some(Format::Claude),
        ".config/opencode/commands" => Some(Format::OpenCode),
        _ => None,
    }
}

/// The format of a home folder of subagents (one of the layouts' `agent_dirs`).
#[must_use]
pub fn agent_format(dir: &str) -> Option<Format> {
    match dir {
        ".claude/agents" | ".grok/agents" => Some(Format::Claude),
        ".config/opencode/agents" => Some(Format::OpenCode),
        ".codex/agents" => Some(Format::Codex),
        _ => None,
    }
}

/// The format of a folder for this kind of definition.
#[must_use]
pub fn format_of(kind: DefKind, dir: &str) -> Option<Format> {
    match kind {
        DefKind::Command => command_format(dir),
        DefKind::Agent => agent_format(dir),
    }
}

/// What goes in a folder of some format for one definition.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Rendered {
    /// A link to the store file itself.
    Store,
    /// A file of the agent's own format, which mxtp writes in its own folder and links.
    File(Vec<u8>),
    /// Nothing: the definition can't be written for this agent without changing what it
    /// does. The reason is in plain words.
    Skip(String),
}

/// Frontmatter keys whose loss changes nothing that matters when a command is written for
/// `OpenCode`: `allowed-tools` only spares Claude Code's questions (`OpenCode` asks by its
/// own permissions), `model` names a Claude model, and an `OpenCode` command is never
/// invoked by the model anyway.
const OPENCODE_COMMAND_KEYS: [&str; 5] = [
    "description",
    "argument-hint",
    "allowed-tools",
    "model",
    "disable-model-invocation",
];

/// The same for a subagent written for `OpenCode` or Codex: `model` and `color` are Claude
/// Code's names. Anything else (`tools`, `permissionMode`, `hooks`, `skills`, …) limits or
/// extends what the subagent does, so a subagent that sets it isn't written for them.
const PORTABLE_AGENT_KEYS: [&str; 4] = ["name", "description", "model", "color"];

/// Renders the definition `name` (its file stem) for a folder of `format`.
#[must_use]
pub fn render(kind: DefKind, format: Format, name: &str, def: &Definition) -> Rendered {
    if format == Format::Claude {
        return Rendered::Store;
    }
    let (portable, agent): (&[&str], &str) = match (kind, format) {
        (DefKind::Command, Format::OpenCode) => (&OPENCODE_COMMAND_KEYS, "OpenCode"),
        (DefKind::Agent, Format::OpenCode) => (&PORTABLE_AGENT_KEYS, "OpenCode"),
        (DefKind::Agent, Format::Codex) => (&PORTABLE_AGENT_KEYS, "Codex"),
        (DefKind::Command, _) => {
            return Rendered::Skip("this agent's commands have no format Mixtape writes".into());
        }
        (DefKind::Agent, Format::Claude) => unreachable!("handled above"),
    };
    let left: Vec<&str> = def
        .keys
        .iter()
        .map(String::as_str)
        .filter(|k| !portable.contains(k))
        .collect();
    if !left.is_empty() {
        return Rendered::Skip(format!(
            "it sets {}, which {agent} has no way to carry over",
            quoted_list(&left)
        ));
    }
    let made_by = format!(
        "Made by Mixtape from {}/{name}.md; edit it there.",
        kind.store_dir()
    );
    match format {
        Format::OpenCode => {
            let description = def.description().unwrap_or(name);
            let mut out = format!("---\n# {made_by}\ndescription: {}\n", yaml_str(description));
            if kind == DefKind::Agent {
                out.push_str("mode: subagent\n");
            }
            out.push_str("---\n");
            out.push_str(&def.body);
            Rendered::File(out.into_bytes())
        }
        Format::Codex => {
            let Some(description) = def.description() else {
                return Rendered::Skip("it has no description, which Codex requires".into());
            };
            if def.body.trim().is_empty() {
                return Rendered::Skip("its prompt is empty, which Codex refuses".into());
            }
            let mut doc = toml_edit::DocumentMut::new();
            doc["name"] = toml_edit::value(name);
            doc["description"] = toml_edit::value(description);
            doc["developer_instructions"] = toml_edit::value(def.body.as_str());
            Rendered::File(format!("# {made_by}\n{doc}").into_bytes())
        }
        Format::Claude => Rendered::Store,
    }
}

/// A YAML double-quoted scalar: JSON's string syntax is a subset of it.
fn yaml_str(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| "\"\"".to_owned())
}

fn quoted_list(items: &[&str]) -> String {
    let q: Vec<String> = items.iter().map(|k| format!("`{k}`")).collect();
    match q.as_slice() {
        [] => String::new(),
        [one] => one.clone(),
        [rest @ .., last] => format!("{} and {last}", rest.join(", ")),
    }
}

/// The store file (Claude Code's format) for a command or subagent found in a folder of
/// `format`, for bringing it into Mixtape: the file itself for Claude Code's format, else
/// its description and prompt, when nothing else in it would be lost.
///
/// # Errors
/// Why it can't be brought in as it is, in plain words.
pub fn to_store(kind: DefKind, format: Format, name: &str, text: &str) -> Result<String, String> {
    let (description, body) = match format {
        Format::Claude => {
            parse(text).map_err(|e| e.to_string())?;
            return Ok(text.to_owned());
        }
        Format::OpenCode => {
            let def = parse(text).map_err(|e| e.to_string())?;
            let portable: &[&str] = match kind {
                DefKind::Command => &["description"],
                DefKind::Agent => &["description", "mode"],
            };
            let left: Vec<&str> = def
                .keys
                .iter()
                .map(String::as_str)
                .filter(|k| !portable.contains(k))
                .collect();
            if !left.is_empty() {
                return Err(format!(
                    "it sets {}, which Mixtape's format has no way to carry",
                    quoted_list(&left)
                ));
            }
            if kind == DefKind::Agent && def.field("mode").is_some_and(|m| m != "subagent") {
                return Err("it is one of OpenCode's main agents, not a subagent".to_owned());
            }
            (def.description().map(str::to_owned), def.body)
        }
        Format::Codex => {
            let doc: toml_edit::DocumentMut = text.parse().map_err(|e: toml_edit::TomlError| {
                format!("it isn't valid TOML: {}", e.message())
            })?;
            let left: Vec<&str> = doc
                .iter()
                .map(|(k, _)| k)
                .filter(|k| !matches!(*k, "name" | "description" | "developer_instructions"))
                .collect();
            if !left.is_empty() {
                return Err(format!(
                    "it sets {}, which Mixtape's format has no way to carry",
                    quoted_list(&left)
                ));
            }
            let get = |k: &str| doc.get(k).and_then(|v| v.as_str()).map(str::to_owned);
            let body = get("developer_instructions").unwrap_or_default();
            (get("description"), body)
        }
    };
    let mut out = String::from("---\n");
    if kind == DefKind::Agent {
        out.push_str("name: ");
        out.push_str(name);
        out.push('\n');
    }
    if let Some(d) = description {
        out.push_str("description: ");
        out.push_str(&yaml_str(&d));
        out.push('\n');
    }
    out.push_str("---\n");
    out.push_str(&body);
    if !out.ends_with('\n') {
        out.push('\n');
    }
    Ok(out)
}

/// Why a store file can't be read as a command or subagent.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
pub enum ParseError {
    #[error("{0}")]
    Frontmatter(#[from] mixtape_core::catalog::FrontmatterError),
    #[error("its frontmatter isn't valid YAML: {0}")]
    Yaml(String),
    #[error("its frontmatter isn't a list of keys")]
    NotAMap,
}

/// Reads a store file (Claude Code's format) into a [`Definition`].
///
/// # Errors
/// An unclosed or invalid frontmatter block.
pub fn parse(text: &str) -> Result<Definition, ParseError> {
    let (front, body) = split_frontmatter(text)?;
    let mut def = Definition {
        body: body.to_owned(),
        ..Definition::default()
    };
    let Some(front) = front.filter(|f| !f.0.trim().is_empty()) else {
        return Ok(def);
    };
    let value: Value = serde_yaml_ng::from_str(front.0)
        .or_else(|e| serde_yaml_ng::from_str(&quote_plain_values(front.0)).map_err(|_| e))
        .map_err(|e| ParseError::Yaml(e.to_string()))?;
    let Value::Mapping(map) = value else {
        return Err(ParseError::NotAMap);
    };
    let mut tools = BTreeMap::new();
    for (k, v) in map {
        let Some(key) = k.as_str().map(str::to_owned) else {
            continue;
        };
        match &v {
            Value::String(s) if key == "tools" || key == "allowed-tools" => {
                tools.insert(key.clone(), split_tools(s));
            }
            Value::Sequence(items) => {
                let names = items.iter().filter_map(Value::as_str).flat_map(split_tools);
                tools.insert(key.clone(), names.collect());
            }
            Value::String(s) => {
                def.fields.insert(key.clone(), s.clone());
            }
            Value::Bool(b) => {
                def.fields.insert(key.clone(), b.to_string());
            }
            Value::Number(n) => {
                def.fields.insert(key.clone(), n.to_string());
            }
            _ => {}
        }
        def.keys.push(key);
    }
    def.tools = tools
        .into_iter()
        .filter(|(k, _)| k == "tools" || k == "allowed-tools" || k == "disallowedTools")
        .collect();
    Ok(def)
}

/// `"Read, Grep"` → `["Read", "Grep"]`; a `Bash(git diff:*)` pattern stays whole.
fn split_tools(s: &str) -> Vec<String> {
    let mut out = Vec::new();
    let (mut depth, mut start) = (0_i32, 0);
    for (i, c) in s.char_indices() {
        match c {
            '(' => depth += 1,
            ')' => depth -= 1,
            ',' if depth == 0 => {
                out.push(s[start..i].trim().to_owned());
                start = i + 1;
            }
            _ => {}
        }
    }
    out.push(s[start..].trim().to_owned());
    out.retain(|t| !t.is_empty());
    out
}

/// Harnesses accept `description: text: with colons` unquoted, so Mixtape does too: each
/// plain `key: value` line's value is quoted before parsing again.
#[must_use]
pub fn quote_plain_values(yaml: &str) -> String {
    yaml.lines()
        .map(|line| {
            let Some((key, value)) = line.split_once(": ") else {
                return line.to_owned();
            };
            let value = value.trim();
            let plain_key = !key.is_empty() && !key.starts_with([' ', '\t', '-', '#']);
            let already =
                value.is_empty() || value.starts_with(['"', '\'', '[', '{', '|', '>', '&', '*']);
            if plain_key && !already {
                format!(
                    "{key}: \"{}\"",
                    value.replace('\\', "\\\\").replace('"', "\\\"")
                )
            } else {
                line.to_owned()
            }
        })
        .collect::<Vec<_>>()
        .join("\n")
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::layouts;

    #[test]
    fn every_command_and_agent_folder_has_a_format() {
        for l in layouts() {
            for d in l.command_dirs {
                assert!(command_format(d).is_some(), "{d}");
            }
            for d in l.agent_dirs {
                assert!(agent_format(d).is_some(), "{d}");
            }
        }
    }

    #[test]
    fn a_folder_shared_by_two_agents_has_one_format() {
        // Grok Build reads Claude Code's folders in Claude Code's format.
        assert_eq!(command_format(".claude/commands"), Some(Format::Claude));
        assert_eq!(agent_format(".claude/agents"), Some(Format::Claude));
        assert_eq!(agent_format(".config/opencode/commands"), None);
    }

    #[test]
    fn tool_lists_split_on_top_level_commas() {
        assert_eq!(
            split_tools("Read, Grep,Bash(git diff:*, x)"),
            ["Read", "Grep", "Bash(git diff:*, x)"]
        );
        let d = parse("---\ntools:\n  - Read\n  - Bash\nname: r\n---\nbody\n").unwrap();
        assert_eq!(d.tools["tools"], ["Read", "Bash"]);
        assert_eq!(d.keys, ["tools", "name"]);
    }

    #[test]
    fn unquoted_colons_and_missing_frontmatter_parse() {
        let d = parse("---\ndescription: Review: the diff\n---\nx").unwrap();
        assert_eq!(d.description(), Some("Review: the diff"));
        let d = parse("Just a prompt\n").unwrap();
        assert_eq!(d.keys, Vec::<String>::new());
        assert_eq!(d.body, "Just a prompt\n");
        assert!(parse("---\n- a\n---\n").is_err());
        assert!(parse("---\na: [\n---\n").is_err());
    }
}
