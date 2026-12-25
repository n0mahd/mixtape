package hubapi

// CoreMCPToolDef defines one MCP tool entry returned by `tools/list`.
type CoreMCPToolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// IsReadOnlyTool reports whether name is one of the 28 read-only Core MCP tools
// permitted under the `mixtape:read` OAuth scope (explicit fail-closed allowlist).
func IsReadOnlyTool(name string) bool {
	switch name {
	case "mixtape_status",
		"list_skills",
		"read_skill",
		"list_hooks",
		"read_hook",
		"list_instructions",
		"read_instruction",
		"list_memory",
		"read_memory",
		"list_mcp_servers",
		"list_machines",
		"list_review_items",
		"list_proposals",
		"list_agent_workspaces",
		"read_agent_workspace",
		"list_discovered_agents",
		"preview_agent_migration",
		"list_routines",
		"read_routine",
		"list_artifacts",
		"read_artifact",
		"read_artifact_file",
		"list_artifact_comments",
		"board_status",
		"board_read_context",
		"board_actions":
		return true
	default:
		return false
	}
}

// IsWriteTool reports whether name is one of the 17 mutating Core MCP tools
// requiring write access (`mixtape:write` or a paired machine gateway token).
func IsWriteTool(name string) bool {
	switch name {
	case "bring_in",
		"upsert_skill",
		"delete_skill",
		"set_skill_placement",
		"upsert_instruction",
		"upsert_memory",
		"set_skill_agents",
		"add_skill_from_github",
		"propose_edit",
		"propose_hook",
		"request_secret_link",
		"backup_agent_workspace",
		"publish_artifact",
		"promote_artifact",
		"reply_artifact_comment",
		"board_reply",
		"board_workflow_action":
		return true
	default:
		return false
	}
}

func objSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	out := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func intProp(desc string, minVal int) map[string]any {
	return map[string]any{"type": "integer", "minimum": minVal, "description": desc}
}

// AllCoreMCPTools returns the complete catalog of all 43 built-in Core MCP
// tools (31 base + 5 board + 7 artifacts).
func AllCoreMCPTools() []CoreMCPToolDef {
	tools := make([]CoreMCPToolDef, 0, 43)
	tools = append(tools, baseCoreMCPTools()...)
	tools = append(tools, boardCoreMCPTools()...)
	tools = append(tools, artifactCoreMCPTools()...)
	return tools
}

// CoreMCPToolsForScope filters the 43 built-in tools by feature flags and
// read/write OAuth scope.
func CoreMCPToolsForScope(artifactsEnabled, canWrite bool) []CoreMCPToolDef {
	candidates := make([]CoreMCPToolDef, 0, 43)
	candidates = append(candidates, baseCoreMCPTools()...)
	candidates = append(candidates, boardCoreMCPTools()...)
	if artifactsEnabled {
		candidates = append(candidates, artifactCoreMCPTools()...)
	}
	if canWrite {
		return candidates
	}
	out := make([]CoreMCPToolDef, 0, 26)
	for _, t := range candidates {
		if IsReadOnlyTool(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func baseCoreMCPTools() []CoreMCPToolDef {
	fileItemSchema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path":    strProp("Plain relative path inside the skill folder."),
			"content": strProp("UTF-8 text content (max 256 KiB)."),
		},
		"required":             []string{"path", "content"},
		"additionalProperties": false,
	}
	return []CoreMCPToolDef{
		{
			Name:        "mixtape_status",
			Description: "Summary of the Mixtape hub: counts of skills, instructions, memory, hooks, MCP servers, paired machines, unsent changes, pending review items, and hub URL.",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "list_skills",
			Description: "List all Global (private/public) and project skills with scope, description, supporting files, and placement exceptions.",
			InputSchema: objSchema(map[string]any{
				"scope": strProp(`Filter by scope: "all" (default), "global", "private", "public", or a registered project name.`),
			}),
		},
		{
			Name:        "read_skill",
			Description: "Read a skill's SKILL.md or an optional supporting/reference file inside its folder.",
			InputSchema: objSchema(map[string]any{
				"name":  strProp("Skill slug (lowercase letters, digits, single hyphens)."),
				"scope": strProp(`Skill home: "private" (default), "public", or a registered project name.`),
				"file":  strProp(`Optional relative file path inside the skill folder (defaults to "SKILL.md").`),
			}, "name"),
		},
		{
			Name:        "list_hooks",
			Description: "List all hooks managed by Mixtape (Global and project hooks) with their mode, event(s), matcher, harnesses, and machine limits.",
			InputSchema: objSchema(map[string]any{
				"scope": strProp(`Filter by scope: "all" (default), "global", or a registered project name.`),
			}),
		},
		{
			Name:        "read_hook",
			Description: "Read a hook's hook.toml, run.sh, and any carried script files inside its folder.",
			InputSchema: objSchema(map[string]any{
				"name":  strProp("Hook slug (lowercase letters, digits, single hyphens)."),
				"scope": strProp(`Hook scope: "global" (default) or a registered project name.`),
			}, "name"),
		},
		{
			Name:        "list_instructions",
			Description: "List Global and project instruction files (AGENTS.md and CLAUDE.md).",
			InputSchema: objSchema(map[string]any{
				"scope": strProp(`Filter by scope: "all" (default), "global", or a registered project name.`),
			}),
		},
		{
			Name:        "read_instruction",
			Description: "Read Global AGENTS.md or a project's AGENTS.md / CLAUDE.md.",
			InputSchema: objSchema(map[string]any{
				"scope": strProp(`Instruction scope: "global" (default) or a registered project name.`),
				"file":  strProp(`File name: "AGENTS.md" (default) or "CLAUDE.md" (for project scopes).`),
			}),
		},
		{
			Name:        "list_memory",
			Description: "List store memory notes in the Knowledge repo, optionally filtered by kind, host, or search query.",
			InputSchema: objSchema(map[string]any{
				"kind":  strProp(`Filter by metadata.type: "user", "feedback", "project", or "reference".`),
				"host":  strProp(`Filter by metadata.host (e.g. "all" or a machine name).`),
				"query": strProp("Case-insensitive substring match against note name or description."),
			}),
		},
		{
			Name:        "read_memory",
			Description: "Read a store memory note from the Knowledge repo (including frontmatter and body).",
			InputSchema: objSchema(map[string]any{
				"name": strProp("Memory note name (file stem) or repo-relative path under memory/."),
			}, "name"),
		},
		{
			Name:        "list_mcp_servers",
			Description: "List configured MCP servers (local, hub, remote, and the built-in mixtape server) and keystore key names (never key values).",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "list_machines",
			Description: "List paired and tracked machines, their last reported applied update, harness counts, gateway token state, and reported problems.",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "list_agent_workspaces",
			Description: "List connected external agent workspaces (<knowledge>/workspaces/<slug>/) with provider, sync mode, file counts, and sync state (zero secret values).",
			InputSchema: objSchema(map[string]any{
				"provider": strProp(`Optional provider filter: "all" (default), "openbot", "grokbot", "muse", or "dot".`),
			}),
		},
		{
			Name:        "read_agent_workspace",
			Description: "Read an external agent workspace's metadata, sync state, and file listing — or one specific workspace file (supports openbot, grokbot, muse, and dot; zero secret values).",
			InputSchema: objSchema(map[string]any{
				"slug": strProp("Agent workspace slug (lowercase letters, digits, single hyphens)."),
				"file": strProp(`Optional workspace-relative file path (e.g. "INSTRUCTIONS.md", "memory/notes.md", "routines/daily.md", "mcp-servers.md", "skills.md"). Omit for metadata, sync state, and file listing.`),
			}, "slug"),
		},
		{
			Name:        "list_discovered_agents",
			Description: "List unimported external agents auto-discovered across paired machines (metadata and aggregate counts only; zero prompt/memory bodies or credentials).",
			InputSchema: objSchema(map[string]any{
				"provider": strProp(`Optional provider filter: "all" (default), "openbot", "grokbot", "muse", or "dot".`),
				"machine":  strProp("Optional paired machine name filter."),
			}),
		},
		{
			Name:        "preview_agent_migration",
			Description: "Preview a read-only cross-platform migration plan for a connected agent workspace (exact/adapted/relink compatibility, secret blocks, relink notices, and deterministic plan_hash; makes no changes).",
			InputSchema: objSchema(map[string]any{
				"slug":         strProp("Source agent workspace slug."),
				"target":       strProp(`Destination platform: "openbot", "grokbot", "muse", "dot", or "mixtape-global".`),
				"mode":         strProp(`Migration mode: "copy" (default) or "move".`),
				"target_slug":  strProp("Optional target workspace slug (for agent platform targets)."),
				"display_name": strProp("Optional target display name."),
				"machine":      strProp("Optional target machine name."),
				"categories":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "slug", "target"),
		},
		{
			Name:        "backup_agent_workspace",
			Description: "Back up an OpenAI Dot agent workspace's Markdown files (INSTRUCTIONS.md, memory/*.md, routines/*.md, skills.md, mcp-servers.md) into Mixtape git (<knowledge>/workspaces/<slug>/). Creates a Dot workspace on first call, refuses overwriting non-Dot workspaces, and rejects any file containing secrets.",
			InputSchema: objSchema(map[string]any{
				"slug":            strProp("Agent workspace slug (lowercase letters, digits, single hyphens)."),
				"display_name":    strProp("Optional human-friendly display name for the Dot workspace."),
				"replace_missing": boolProp("When true, removes previously backed-up Markdown files omitted from this snapshot. Defaults to false (incremental push preserves untouched notes)."),
				"files": map[string]any{
					"type":        "array",
					"minItems":    1,
					"maxItems":    500,
					"description": "Non-empty list of workspace Markdown files to back up (allowlisted paths: INSTRUCTIONS.md, memory/*.md, routines/*.md, skills.md, mcp-servers.md).",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path":    strProp(`Workspace-relative Markdown path ("INSTRUCTIONS.md", "memory/*.md", "routines/*.md", "skills.md", or "mcp-servers.md").`),
							"content": strProp("UTF-8 Markdown content (max 512 KiB; secrets are refused)."),
						},
						"required":             []string{"path", "content"},
						"additionalProperties": false,
					},
				},
			}, "slug", "files"),
		},
		{
			Name:        "list_routines",
			Description: "List backed-up global routines (<knowledge>/routines/<slug>/) and external agent workspace routines (<knowledge>/workspaces/<agent>/routines/*.md) with schedule metadata, scanner flags, and sync status (zero secret values).",
			InputSchema: objSchema(map[string]any{
				"scope":  strProp(`Optional scope filter: "all" (default), "global", or "agent:<slug>".`),
				"source": strProp(`Optional source filter: "all" (default), "t3", "openbot", or "manual".`),
			}),
		},
		{
			Name:        "read_routine",
			Description: "Read a backed-up global routine (routine.toml metadata, PROMPT.md, optional non-executable 0644 gate.sh backup, and scanner flags) or an agent workspace routine (<knowledge>/workspaces/<agent>/routines/<slug>.md) with zero secret values.",
			InputSchema: objSchema(map[string]any{
				"slug":  strProp("Routine slug (or filename stem for an agent workspace routine)."),
				"agent": strProp("Optional agent workspace slug to read <knowledge>/workspaces/<agent>/routines/<slug>.md."),
			}, "slug"),
		},
		{
			Name:        "list_review_items",
			Description: "Everything the hub flags, each with its fix (never file contents or key values).",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "bring_in",
			Description: "Fold items from list_review_items into Mixtape by id (or all: true). Hooks are staged as non-executable proposals for owner passkey review.",
			InputSchema: objSchema(map[string]any{
				"ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "maxItems": 200},
				"all": boolProp("Bring in every item list_review_items offers to bring in."),
			}),
		},
		{
			Name:        "upsert_skill",
			Description: "Create or update a skill's SKILL.md and optional supporting text files without execute bits; enforces Decision 0109 Markdown-only fallback when automated.",
			InputSchema: objSchema(map[string]any{
				"name":      strProp("Skill slug (lowercase a-z, 0-9, single hyphens)."),
				"scope":     strProp(`Target home: "private" (default) or a registered project name.`),
				"content":   strProp("Full text of SKILL.md (frontmatter + markdown body)."),
				"files":     map[string]any{"type": "array", "items": fileItemSchema},
				"automated": boolProp("Enforces Decision 0109 Markdown-only boundary and Dreaming scopes."),
				"summary":   strProp("Optional short rationale if falling back to a proposal."),
			}, "name", "content"),
		},
		{
			Name:        "delete_skill",
			Description: "Safely delete a skill folder and clean up its placement entry in one git commit.",
			InputSchema: objSchema(map[string]any{
				"name":  strProp("Skill slug to delete."),
				"scope": strProp(`Skill home: "private" (default), "public", or a registered project name.`),
			}, "name"),
		},
		{
			Name:        "set_skill_placement",
			Description: "Update a skill's exceptions in mixtape/placements.toml (agents_off and/or only_projects) in one git commit.",
			InputSchema: objSchema(map[string]any{
				"name":          strProp("Skill slug."),
				"scope":         strProp(`Skill home: "private" (default), "public", or a registered project name.`),
				"agents_off":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"only_projects": map[string]any{"type": []string{"array", "null"}, "items": map[string]any{"type": "string"}},
			}, "name"),
		},
		{
			Name:        "upsert_instruction",
			Description: "Create or update Global AGENTS.md or a project's AGENTS.md / CLAUDE.md in one git commit.",
			InputSchema: objSchema(map[string]any{
				"scope":   strProp(`Target scope: "global" (default) or a registered project name.`),
				"file":    strProp(`File name: "AGENTS.md" (default) or "CLAUDE.md" (project scopes only).`),
				"content": strProp("Full markdown content of the instruction file."),
			}, "content"),
		},
		{
			Name:        "upsert_memory",
			Description: "Create or update a store memory note in Knowledge's memory/ folder in one git commit.",
			InputSchema: objSchema(map[string]any{
				"name":    strProp("Note slug or relative path under memory/."),
				"content": strProp("Full markdown content (with optional YAML frontmatter)."),
			}, "name", "content"),
		},
		{
			Name:        "set_skill_agents",
			Description: "Turn a skill on or off for one agent (or every agent) in mixtape/placements.toml.",
			InputSchema: objSchema(map[string]any{
				"name":  strProp("Skill slug."),
				"scope": strProp(`"private" (default), "public", or a registered project name.`),
				"agent": strProp("Agent id; omit for every agent."),
				"on":    boolProp("true turns it on, false off."),
			}, "name", "on"),
		},
		{
			Name:        "add_skill_from_github",
			Description: "Add skills from a public GitHub repository (owner/repo or URL); refuses flagged skills or runnable scripts for agents.",
			InputSchema: objSchema(map[string]any{
				"repo":    strProp("owner/repo or a github.com URL."),
				"git_ref": strProp("Branch, tag, or commit."),
				"target":  strProp(`"private" (Global, default) or a registered project name.`),
				"names":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			}, "repo"),
		},
		{
			Name:        "list_proposals",
			Description: "List pending proposals waiting for the owner on the hub (never file contents).",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "propose_edit",
			Description: "Stage a reviewable create or edit proposal for memory, instruction, or skill (obeying 3-way Dreaming scopes when automated; agents can never self-approve).",
			InputSchema: objSchema(map[string]any{
				"target":    map[string]any{"type": "string", "enum": []string{"memory", "instruction", "skill"}},
				"name":      strProp("Note slug/path for memory, or skill slug for skill."),
				"scope":     strProp("Scope for instruction or skill."),
				"file":      strProp("Optional target file name."),
				"content":   strProp("Full UTF-8 text of the target file."),
				"files":     map[string]any{"type": "array", "maxItems": 50, "items": fileItemSchema},
				"summary":   strProp("Short rationale explaining what changed and why."),
				"automated": boolProp("When true, enforces Dreaming 3-way scope policy (Off/Suggest/On) and Decision 0109."),
			}, "target", "summary"),
		},
		{
			Name:        "propose_hook",
			Description: "Stage a new Global hook or edit proposal outside git for owner passkey approval (never commits or syncs live).",
			InputSchema: objSchema(map[string]any{
				"name":        strProp("Hook slug."),
				"scope":       strProp(`Hook scope: "global" (default).`),
				"mode":        map[string]any{"type": "string", "enum": []string{"standard", "custom"}, "description": `Hook mode: "standard" (default, single event) or "custom" (code-backed script receiving MIXTAPE_HOOK_EVENT across one or more events).`},
				"event":       strProp(`Standard-mode lifecycle event: "session-start", "user-prompt", "pre-tool-use", "post-tool-use", or "stop". Required for mode "standard"; omit for mode "custom".`),
				"events":      map[string]any{"type": "array", "minItems": 1, "maxItems": 5, "items": map[string]any{"type": "string", "enum": []string{"session-start", "user-prompt", "pre-tool-use", "post-tool-use", "stop"}}, "description": `Custom-mode lifecycle events (1 to 5 unique event IDs; tool events are optional). Required for mode "custom"; omit for mode "standard".`},
				"description": strProp("One-line description."),
				"matcher":     strProp("Optional tool matcher (only valid when pre-tool-use or post-tool-use is configured)."),
				"timeout":     intProp("Optional timeout in seconds (1..3600).", 1),
				"harnesses":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"machines":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"script":      strProp("Full text of run.sh (must start with #!)."),
				"run_sh":      strProp("Alias for script."),
				"files": map[string]any{
					"type":     "array",
					"maxItems": 20,
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path":       strProp("Plain relative path inside hook folder."),
							"content":    strProp("UTF-8 text content."),
							"executable": boolProp("Whether to mark executable if approved."),
						},
						"required":             []string{"path", "content"},
						"additionalProperties": false,
					},
				},
			}, "name"),
		},
		{
			Name:        "request_secret_link",
			Description: "Create a single-use 30-minute browser link so the owner can enter an MCP secret or finish OAuth without pasting credentials into chat.",
			InputSchema: objSchema(map[string]any{
				"key_name":     strProp("Keystore secret name."),
				"oauth_server": strProp("Slug of an OAuth2 remote MCP server."),
				"note":         strProp("Short context shown on the connection page."),
			}),
		},
	}
}

func artifactCoreMCPTools() []CoreMCPToolDef {
	return []CoreMCPToolDef{
		{
			Name:        "list_artifacts",
			Description: "List the owner's Artifacts (small static sites published to the hub).",
			InputSchema: objSchema(nil),
		},
		{
			Name:        "read_artifact",
			Description: "Read one artifact's details, versions, files, and links.",
			InputSchema: objSchema(map[string]any{
				"slug":    strProp("Artifact slug."),
				"version": intProp("Optional version number.", 1),
			}, "slug"),
		},
		{
			Name:        "read_artifact_file",
			Description: "Read one text file (up to 1 MiB) of an artifact's version.",
			InputSchema: objSchema(map[string]any{
				"slug":    strProp("Artifact slug."),
				"version": intProp("Optional version number.", 1),
				"path":    strProp("File path inside the site."),
			}, "slug", "path"),
		},
		{
			Name:        "publish_artifact",
			Description: "Publish a new version of an artifact with inline files (public/shared publishes land in preview for owner promotion).",
			InputSchema: objSchema(map[string]any{
				"slug":         strProp("Artifact slug."),
				"title":        strProp("Optional title."),
				"message":      strProp("Version change message."),
				"base_version": intProp("Optional base version.", 1),
				"delete_paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				"target":       map[string]any{"type": "string", "enum": []string{"live", "preview"}},
				"files": map[string]any{
					"type": "array",
					"items": map[string]any{
						"type": "object",
						"properties": map[string]any{
							"path":     strProp("Relative file path."),
							"content":  strProp("File content."),
							"encoding": map[string]any{"type": "string", "enum": []string{"utf8", "base64"}},
						},
						"required":             []string{"path", "content"},
						"additionalProperties": false,
					},
				},
			}, "slug", "files"),
		},
		{
			Name:        "promote_artifact",
			Description: "Make a version of a private artifact live (agents cannot promote public/shared artifacts).",
			InputSchema: objSchema(map[string]any{
				"slug":    strProp("Artifact slug."),
				"version": intProp("Version number to promote.", 1),
			}, "slug", "version"),
		},
		{
			Name:        "list_artifact_comments",
			Description: "List comments on an artifact.",
			InputSchema: objSchema(map[string]any{
				"slug":            strProp("Artifact slug."),
				"version":         intProp("Optional version filter.", 1),
				"unresolved_only": boolProp("Only return unresolved comments."),
			}, "slug"),
		},
		{
			Name:        "reply_artifact_comment",
			Description: "Reply to an artifact comment (resolve: true is refused for agents).",
			InputSchema: objSchema(map[string]any{
				"slug":       strProp("Artifact slug."),
				"comment_id": strProp("Comment id to reply to."),
				"body":       strProp("Reply text."),
				"resolve":    boolProp("Refused for agents; only the owner resolves comments."),
			}, "slug", "comment_id", "body"),
		},
	}
}
