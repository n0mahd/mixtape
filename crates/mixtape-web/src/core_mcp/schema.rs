//! Tool definitions and JSON Schemas for the built-in Mixtape MCP server, kept as plain
//! data: each tool's `name`, `description` and `inputSchema`, in `tools.json`, and the
//! Artifacts tools in `artifact_tools.json`, listed only while Artifacts is on.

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

/// Every tool `/gateway/mixtape` lists, in stable order, as a JSON array: the Artifacts
/// tools only while `artifacts` (Artifacts is on).
pub(super) fn tools(artifacts: bool) -> Value {
    let mut all = core().to_vec();
    if artifacts {
        all.extend_from_slice(artifact_tools());
    }
    Value::Array(all)
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;

    use super::{artifact_tools, tools};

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
        let all = tools(true);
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
        let off = tools(false);
        let off = off.as_array().unwrap();
        assert_eq!(off.len() + artifact_tools().len(), list.len());
        for t in artifact_tools() {
            assert!(
                !off.contains(t),
                "{} is listed while Artifacts is off",
                t["name"]
            );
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
