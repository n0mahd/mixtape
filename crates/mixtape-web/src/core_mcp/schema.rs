//! Tool definitions and JSON Schemas for the built-in Mixtape MCP server, kept as plain
//! data: each tool's `name`, `description` and `inputSchema`, in `tools.json`, the
//! Artifacts tools in `artifact_tools.json` (listed only while Artifacts is on), and the
//! Subagents tools in `subagent_tools.json` (listed only while Subagents is on).

use serde_json::Value;

/// The tools always listed, parsed once.
fn core() -> &'static [Value] {
    static TOOLS: std::sync::LazyLock<Vec<Value>> = std::sync::LazyLock::new(|| {
        serde_json::from_str(include_str!("tools.json")).expect("tools.json is valid JSON")
    });
    &TOOLS
}

/// The Artifacts tools (decision 0111), parsed once.
pub(super) fn artifact_tools() -> &'static [Value] {
    static TOOLS: std::sync::LazyLock<Vec<Value>> = std::sync::LazyLock::new(|| {
        serde_json::from_str(include_str!("artifact_tools.json"))
            .expect("artifact_tools.json is valid JSON")
    });
    &TOOLS
}

/// The Subagents tools, parsed once.
pub(super) fn subagent_tools() -> &'static [Value] {
    static TOOLS: std::sync::LazyLock<Vec<Value>> = std::sync::LazyLock::new(|| {
        serde_json::from_str(include_str!("subagent_tools.json"))
            .expect("subagent_tools.json is valid JSON")
    });
    &TOOLS
}

/// Every tool `/gateway/mixtape` (or `/mcp`) lists, in stable order, as a JSON array:
/// the Artifacts tools only while `artifacts` is on, the Subagents tools only while
/// `subagents` is on, and write tools only while `can_write` is true.
pub(super) fn tools_for_scope(artifacts: bool, subagents: bool, can_write: bool) -> Value {
    let mut all = core().to_vec();
    if artifacts {
        all.extend_from_slice(artifact_tools());
    }
    if subagents {
        all.extend_from_slice(subagent_tools());
    }
    if !can_write {
        all.retain(|t| {
            t.get("name")
                .and_then(Value::as_str)
                .is_some_and(super::is_read_only_tool)
        });
    }
    Value::Array(all)
}

#[cfg(test)]
pub(super) fn tools(artifacts: bool, subagents: bool) -> Value {
    tools_for_scope(artifacts, subagents, true)
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;

    use super::{artifact_tools, subagent_tools, tools};

    /// The names `dispatch_tool` answers, read from its match arms.
    fn dispatched() -> BTreeSet<String> {
        let source = include_str!("mod.rs");
        let start = source
            .find("async fn dispatch_tool")
            .expect("dispatch_tool");
        let body = &source[start..];
        let body = &body[..body
            .find("_ => ToolOutcome::Unknown")
            .expect("fallback arm")];
        body.lines()
            .filter_map(|l| {
                let l = l.trim_start();
                let rest = l.strip_prefix('"')?;
                let (name, after) = rest.split_once('"')?;
                after
                    .trim_start()
                    .starts_with("=>")
                    .then(|| name.to_owned())
            })
            .collect()
    }

    #[test]
    fn every_listed_tool_is_dispatched_and_every_dispatched_tool_is_listed() {
        let all = tools(true, true);
        let list = all.as_array().expect("an array");
        let mut names = BTreeSet::new();
        for tool in list {
            let name = tool["name"].as_str().expect("a name");
            assert!(names.insert(name.to_owned()), "{name} is listed twice");
            assert!(tool["description"].as_str().is_some_and(|d| !d.is_empty()));
            assert_eq!(tool["inputSchema"]["type"], "object", "{name}");
            assert_eq!(tool.as_object().unwrap().len(), 3, "{name}");
        }
        assert_eq!(names, dispatched());
        let off = tools(false, false);
        let off = off.as_array().unwrap();
        assert_eq!(
            off.len() + artifact_tools().len() + subagent_tools().len(),
            list.len()
        );
        for t in artifact_tools() {
            assert!(
                !off.contains(t),
                "{} is listed while Artifacts is off",
                t["name"]
            );
        }
        for t in subagent_tools() {
            assert!(
                !off.contains(t),
                "{} is listed while Subagents is off",
                t["name"]
            );
        }
    }

    #[test]
    fn read_and_write_tool_partition_covers_every_dispatched_tool() {
        let all = dispatched();
        for name in &all {
            let ro = super::super::is_read_only_tool(name);
            let wr = super::super::is_write_tool(name);
            assert!(
                ro ^ wr,
                "tool {name} must be classified as exclusively read-only or write"
            );
        }
        let ro_list = super::tools_for_scope(true, true, false);
        for t in ro_list.as_array().unwrap() {
            let name = t["name"].as_str().unwrap();
            assert!(super::super::is_read_only_tool(name), "{name}");
            assert!(!super::super::is_write_tool(name), "{name}");
        }
    }

    #[test]
    fn no_artifact_tool_changes_who_sees_an_artifact() {
        let names: Vec<&str> = artifact_tools()
            .iter()
            .map(|t| t["name"].as_str().unwrap())
            .collect();
        for word in ["visib", "share", "domain", "delete", "restore"] {
            assert!(
                !names.iter().any(|n| n.contains(word)),
                "an agent tool named for {word}: {names:?}"
            );
        }
    }
}
