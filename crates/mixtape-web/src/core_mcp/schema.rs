//! Tool definitions and JSON Schemas for the built-in Mixtape MCP server.

use serde_json::{Value, json};

/// All tools exposed by `/gateway/mixtape`, in stable order, as a JSON array: built once,
/// on the first `tools/list`.
pub(super) fn tools() -> &'static Value {
    static TOOLS: std::sync::LazyLock<Value> = std::sync::LazyLock::new(|| Value::Array(build()));
    &TOOLS
}

#[allow(clippy::too_many_lines)]
fn build() -> Vec<Value> {
    vec![
        tool(
            "mixtape_status",
            "Summary of the Mixtape hub: counts of skills, instructions, memory, hooks, MCP servers, paired machines, unsent changes, pending review items, and hub URL.",
            json!({
                "type": "object",
                "properties": {},
                "additionalProperties": false
            }),
        ),
        tool(
            "list_skills",
            "List all Global (private/public) and project skills with scope, description, supporting files, and placement exceptions.",
            json!({
                "type": "object",
                "properties": {
                    "scope": {
                        "type": "string",
                        "description": "Filter by scope: \"all\" (default), \"global\", \"private\", \"public\", or a registered project name."
                    }
                },
                "additionalProperties": false
            }),
        ),
        tool(
            "read_skill",
            "Read a skill's SKILL.md or an optional supporting/reference file inside its folder.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Skill slug (lowercase letters, digits, single hyphens)."
                    },
                    "scope": {
                        "type": "string",
                        "description": "Skill home: \"private\" (default), \"public\", or a registered project name."
                    },
                    "file": {
                        "type": "string",
                        "description": "Optional relative file path inside the skill folder (defaults to \"SKILL.md\")."
                    }
                },
                "required": ["name"],
                "additionalProperties": false
            }),
        ),
        tool(
            "list_hooks",
            "List all hooks managed by Mixtape (Global and project hooks) with their event, matcher, harnesses, and machine limits.",
            json!({
                "type": "object",
                "properties": {
                    "scope": {
                        "type": "string",
                        "description": "Filter by scope: \"all\" (default), \"global\", or a registered project name."
                    }
                },
                "additionalProperties": false
            }),
        ),
        tool(
            "read_hook",
            "Read a hook's hook.toml, run.sh, and any carried script files inside its folder.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Hook slug (lowercase letters, digits, single hyphens)."
                    },
                    "scope": {
                        "type": "string",
                        "description": "Hook scope: \"global\" (default) or a registered project name."
                    }
                },
                "required": ["name"],
                "additionalProperties": false
            }),
        ),
        tool(
            "list_instructions",
            "List Global and project instruction files (AGENTS.md and CLAUDE.md).",
            json!({
                "type": "object",
                "properties": {
                    "scope": {
                        "type": "string",
                        "description": "Filter by scope: \"all\" (default), \"global\", or a registered project name."
                    }
                },
                "additionalProperties": false
            }),
        ),
        tool(
            "read_instruction",
            "Read Global AGENTS.md or a project's AGENTS.md / CLAUDE.md.",
            json!({
                "type": "object",
                "properties": {
                    "scope": {
                        "type": "string",
                        "description": "Instruction scope: \"global\" (default) or a registered project name."
                    },
                    "file": {
                        "type": "string",
                        "description": "File name: \"AGENTS.md\" (default) or \"CLAUDE.md\" (for project scopes)."
                    }
                },
                "additionalProperties": false
            }),
        ),
        tool(
            "list_memory",
            "List store memory notes in the Knowledge repo, optionally filtered by kind, host, or search query.",
            json!({
                "type": "object",
                "properties": {
                    "kind": {
                        "type": "string",
                        "description": "Filter by metadata.type: \"user\", \"feedback\", \"project\", or \"reference\"."
                    },
                    "host": {
                        "type": "string",
                        "description": "Filter by metadata.host (e.g. \"all\" or a machine name)."
                    },
                    "query": {
                        "type": "string",
                        "description": "Case-insensitive substring match against note name or description."
                    }
                },
                "additionalProperties": false
            }),
        ),
        tool(
            "read_memory",
            "Read a store memory note from the Knowledge repo (including frontmatter and body).",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Memory note name (file stem) or repo-relative path under memory/."
                    }
                },
                "required": ["name"],
                "additionalProperties": false
            }),
        ),
        tool(
            "list_mcp_servers",
            "List configured MCP servers (local, hub, remote, and the built-in mixtape server) and keystore key names (never key values).",
            json!({
                "type": "object",
                "properties": {},
                "additionalProperties": false
            }),
        ),
        tool(
            "list_machines",
            "List paired and tracked machines, their last reported applied update, harness counts, gateway token state, and reported problems.",
            json!({
                "type": "object",
                "properties": {},
                "additionalProperties": false
            }),
        ),
        tool(
            "upsert_skill",
            "Create or update a skill's SKILL.md and optional supporting files in one git commit. Changes commit locally and reach machines only after you tap your passkey on the hub.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Skill slug (lowercase a-z, 0-9, single hyphens)."
                    },
                    "scope": {
                        "type": "string",
                        "description": "Target home: \"private\" (default) or a registered project name. Public skills are managed by hand."
                    },
                    "content": {
                        "type": "string",
                        "description": "Full text of SKILL.md (frontmatter + markdown body)."
                    },
                    "files": {
                        "type": "array",
                        "description": "Optional supporting text files to write inside the skill folder in the same commit.",
                        "items": {
                            "type": "object",
                            "properties": {
                                "path": {
                                    "type": "string",
                                    "description": "Plain relative path inside the skill folder (e.g. \"references/guide.md\")."
                                },
                                "content": {
                                    "type": "string",
                                    "description": "UTF-8 text content (max 256 KiB)."
                                }
                            },
                            "required": ["path", "content"],
                            "additionalProperties": false
                        }
                    }
                },
                "required": ["name", "content"],
                "additionalProperties": false
            }),
        ),
        tool(
            "delete_skill",
            "Safely delete a skill folder and clean up its placement entry in one git commit. Changes reach machines only after a passkey tap on the hub.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Skill slug to delete."
                    },
                    "scope": {
                        "type": "string",
                        "description": "Skill home: \"private\" (default), \"public\", or a registered project name."
                    }
                },
                "required": ["name"],
                "additionalProperties": false
            }),
        ),
        tool(
            "set_skill_placement",
            "Update a skill's exceptions in mixtape/placements.toml (agents_off and/or only_projects) in one git commit. Changes reach machines only after a passkey tap on the hub.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Skill slug."
                    },
                    "scope": {
                        "type": "string",
                        "description": "Skill home: \"private\" (default), \"public\", or a registered project name."
                    },
                    "agents_off": {
                        "type": "array",
                        "description": "Agent IDs to switch this skill off for (e.g. [\"codex\", \"pi\"]). Pass [] to turn on for all agents.",
                        "items": { "type": "string" }
                    },
                    "only_projects": {
                        "type": ["array", "null"],
                        "description": "For Global skills: restrict to only these registered project names, or null to use globally everywhere.",
                        "items": { "type": "string" }
                    }
                },
                "required": ["name"],
                "additionalProperties": false
            }),
        ),
        tool(
            "upsert_hook",
            "Create or update a Global hook (hook.toml, run.sh, and executable carried script) in hooks/<name>/ in one git commit. Refuses secrets. Changes reach machines only after you review and tap your passkey on the hub.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Hook slug (lowercase a-z, 0-9, single hyphens)."
                    },
                    "event": {
                        "type": "string",
                        "enum": ["session-start", "user-prompt", "pre-tool-use", "post-tool-use", "stop"],
                        "description": "Mixtape hook event."
                    },
                    "description": {
                        "type": "string",
                        "description": "Optional one-line description for hook.toml."
                    },
                    "matcher": {
                        "type": ["string", "null"],
                        "description": "Optional tool matcher for tool events (e.g. \"Bash\" or \"Edit|Write\")."
                    },
                    "timeout": {
                        "type": ["integer", "null"],
                        "description": "Optional timeout in seconds."
                    },
                    "harnesses": {
                        "type": ["array", "null"],
                        "description": "Optional list of harness IDs (e.g. [\"claude-code\", \"codex\"]). Omit for all harnesses supporting the event.",
                        "items": { "type": "string" }
                    },
                    "machines": {
                        "type": ["array", "null"],
                        "description": "Optional non-empty list of machine names to restrict the hook to.",
                        "items": { "type": "string" }
                    },
                    "script_filename": {
                        "type": "string",
                        "description": "Plain filename for the carried script inside hooks/<name>/ (e.g. \"guard.py\"). Must not be hook.toml or run.sh."
                    },
                    "script_content": {
                        "type": "string",
                        "description": "Executable script text (include a shebang such as #!/bin/sh or #!/usr/bin/env python3; max 256 KiB; secrets refused)."
                    }
                },
                "required": ["name", "event", "script_filename", "script_content"],
                "additionalProperties": false
            }),
        ),
        tool(
            "upsert_instruction",
            "Create or update Global AGENTS.md or a project's AGENTS.md / CLAUDE.md in one git commit. Changes reach machines only after a passkey tap on the hub.",
            json!({
                "type": "object",
                "properties": {
                    "scope": {
                        "type": "string",
                        "description": "Target scope: \"global\" (default) or a registered project name."
                    },
                    "file": {
                        "type": "string",
                        "description": "File name: \"AGENTS.md\" (default) or \"CLAUDE.md\" (project scopes only)."
                    },
                    "content": {
                        "type": "string",
                        "description": "Full markdown content of the instruction file."
                    }
                },
                "required": ["content"],
                "additionalProperties": false
            }),
        ),
        tool(
            "upsert_memory",
            "Create or update a store memory note in the Knowledge repo's memory/ folder in one git commit.",
            json!({
                "type": "object",
                "properties": {
                    "name": {
                        "type": "string",
                        "description": "Note slug (e.g. \"deploy-notes\" -> memory/deploy-notes.md) or relative path under memory/ (e.g. \"memory/hosts/laptop/disk.md\")."
                    },
                    "content": {
                        "type": "string",
                        "description": "Full markdown content (with optional YAML frontmatter)."
                    }
                },
                "required": ["name", "content"],
                "additionalProperties": false
            }),
        ),
        tool(
            "set_skill_agents",
            "Turn a skill on or off for one agent (or every agent) in mixtape/placements.toml, as one git commit. Waits for the owner's passkey tap like every write here.",
            json!({
                "type": "object",
                "properties": {
                    "name": { "type": "string", "description": "Skill slug." },
                    "scope": {
                        "type": "string",
                        "description": "\"private\" (default), \"public\", or a registered project name."
                    },
                    "agent": {
                        "type": "string",
                        "description": "Agent id such as \"claude-code\", \"codex\", \"opencode\", \"pi\", \"antigravity\", \"cursor\", \"gemini-cli\"; omit for every agent."
                    },
                    "on": { "type": "boolean", "description": "true turns it on, false off." }
                },
                "required": ["name", "on"],
                "additionalProperties": false
            }),
        ),
        tool(
            "add_skill_from_github",
            "Add skills from a public GitHub repository (owner/repo, a GitHub URL, or a URL to a folder). Every file is checked against its git SHA and scanned; a flagged skill or one with a runnable script is refused (the owner adds those on the hub's Add from GitHub page). Commits to git on the hub and waits for the owner's passkey tap.",
            json!({
                "type": "object",
                "properties": {
                    "repo": { "type": "string", "description": "owner/repo or a github.com URL." },
                    "git_ref": { "type": "string", "description": "Branch, tag or commit (default: the repository's default branch)." },
                    "target": {
                        "type": "string",
                        "description": "\"private\" (Global, default) or a registered project name."
                    },
                    "names": {
                        "type": "array",
                        "items": { "type": "string" },
                        "description": "Skill names to add; omit to add every skill found."
                    }
                },
                "required": ["repo"],
                "additionalProperties": false
            }),
        ),
        tool(
            "list_proposals",
            "List what paired machines proposed and is waiting for the owner on the hub (notes, skills, hooks, edits): id, kind, machine, where it goes, scanner flags. Never file contents. The owner brings them in or declines them on the hub.",
            json!({
                "type": "object",
                "properties": {},
                "additionalProperties": false
            }),
        ),
    ]
}

#[allow(clippy::needless_pass_by_value)]
fn tool(name: &str, description: &str, input_schema: Value) -> Value {
    json!({
        "name": name,
        "description": description,
        "inputSchema": input_schema,
    })
}
