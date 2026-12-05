//! Tool definitions and JSON Schemas for the built-in Mixtape MCP server, kept as plain
//! data in `tools.json`: each tool's `name`, `description` and `inputSchema`.

use serde_json::Value;

/// All tools exposed by `/gateway/mixtape`, in stable order, as a JSON array: parsed once,
/// on the first `tools/list`.
pub(super) fn tools() -> &'static Value {
    static TOOLS: std::sync::LazyLock<Value> = std::sync::LazyLock::new(|| {
        serde_json::from_str(include_str!("tools.json")).expect("tools.json is valid JSON")
    });
    &TOOLS
}

#[cfg(test)]
mod tests {
    use std::collections::BTreeSet;

    use super::tools;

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
        let list = tools().as_array().expect("an array");
        let mut names = BTreeSet::new();
        for tool in list {
            let name = tool["name"].as_str().expect("a name");
            assert!(names.insert(name.to_owned()), "{name} is listed twice");
            assert!(tool["description"].as_str().is_some_and(|d| !d.is_empty()));
            assert_eq!(tool["inputSchema"]["type"], "object", "{name}");
            assert_eq!(tool.as_object().unwrap().len(), 3, "{name}");
        }
        assert_eq!(names, dispatched());
    }
}
