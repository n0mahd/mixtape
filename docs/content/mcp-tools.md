---
title: Built-in MCP Server Reference
nav_title: MCP tools reference
description: Complete input schemas and behaviour for every tool on Mixtape's built-in MCP server (/gateway/mixtape).
section: For AI agents
order: 2
---

Every Mixtape hub exposes a built-in Streamable HTTP MCP server at `<hub>/gateway/mixtape`. Paired machines authenticate with their per-machine gateway token. Every write tool commits to git on the hub (`Mixtape-Change: mcp`) and syncs automatically while background sync is on. The [artifact tools](#artifact-tools) are the exception: artifacts live on the hub outside git.

## Read tools

### `mixtape_status`

Returns a summary of the Mixtape hub: counts of skills, instructions, memory notes, hooks, MCP servers, paired machines, unsent changes, pending review items, and hub URL.

- **Arguments:** none (`{}`).

### `list_machines`

Lists paired and tracked machines, their last reported applied update, harness counts, gateway token state, and reported machine faults.

- **Arguments:** none (`{}`).

### `list_skills`

Lists all Global (`private` and `public`) and project skills with scope, description, supporting files, and placement exceptions.

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | Filter by `"all"` (default), `"global"`, `"private"`, `"public"`, or a registered project name. |

### `read_skill`

Reads a skill's `SKILL.md` or an optional supporting/reference file inside its folder.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Skill slug (lowercase letters, digits, single hyphens). |
| `scope` | `string` | No | `"private"` (default), `"public"`, or a registered project name. |
| `file` | `string` | No | Relative file path inside the skill folder (defaults to `"SKILL.md"`). |

### `list_instructions`

Lists Global and project instruction files (`AGENTS.md` and `CLAUDE.md`).

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | `"all"` (default), `"global"`, or a registered project name. |

### `read_instruction`

Reads Global `AGENTS.md` or a project's `AGENTS.md` / `CLAUDE.md`.

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | `"global"` (default) or a registered project name. |
| `file` | `string` | No | `"AGENTS.md"` (default) or `"CLAUDE.md"` (project scopes only). |

### `list_memory`

Lists store memory notes in the Knowledge repo, optionally filtered by kind, host, or search query.

| Argument | Type | Required | Description |
|---|---|---|---|
| `kind` | `string` | No | Filter by frontmatter `type`: `"user"`, `"feedback"`, `"project"`, or `"reference"`. |
| `host` | `string` | No | Filter by frontmatter `host` (e.g. `"all"` or a machine name). |
| `query` | `string` | No | Case-insensitive substring match against note name or description. |

### `read_memory`

Reads a store memory note from the Knowledge repo (including frontmatter and body).

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Memory note name (file stem) or repo-relative path under `memory/`. |

### `list_hooks`

Lists all hooks managed by Mixtape (Global and project hooks) with their event, matcher, harnesses, and machine limits.

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | `"all"` (default), `"global"`, or a registered project name. |

### `read_hook`

Reads a hook's `hook.toml`, `run.sh`, and any carried script files inside its folder.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Hook slug (lowercase letters, digits, single hyphens). |
| `scope` | `string` | No | `"global"` (default) or a registered project name. |

### `list_mcp_servers`

Lists configured MCP servers (`local`, `hub`, `remote`, and the built-in `mixtape` server) and keystore key names (never key values).

- **Arguments:** none (`{}`).

### `list_proposals`

Lists what paired machines proposed and is waiting for the owner on the hub (notes, skills, hooks, edits): id, kind, machine, destination, and scanner flags. Never returns raw file contents; the owner reviews and imports or declines them on the hub.

- **Arguments:** none (`{}`).

### `request_secret_link`

Creates a single-use 30-minute browser link (`/mcp/connect/<id>`) on the hub so the owner can enter an MCP keystore secret or finish an MCP OAuth2 sign-in in their passkey-authenticated browser without pasting credentials into chat.

- **Arguments:** `key_name` (keystore secret name) or `oauth_server` (slug of a remote server with `auth = "oauth2"`), plus optional `note`.

## Write tools

All write tools perform atomic git commits on the hub. While background sync is enabled, changes distribute automatically; when paused, they wait for the owner on the hub.

### `upsert_skill`

Creates or updates a skill's `SKILL.md` and optional supporting text files in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Skill slug (lowercase `a-z`, `0-9`, single hyphens). |
| `content` | `string` | Yes | Full text of `SKILL.md` (frontmatter + markdown body). |
| `scope` | `string` | No | `"private"` (default) or a registered project name. Public skills are edited by hand. |
| `files` | `array` | No | Optional supporting UTF-8 text files (`{ "path": "references/guide.md", "content": "..." }`, max 256 KiB each). |

### `delete_skill`

Safely deletes a skill folder and removes its placement entry in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Skill slug to delete. |
| `scope` | `string` | No | `"private"` (default), `"public"`, or a registered project name. |

### `set_skill_agents`

Turns a skill on or off for one agent (or every agent) in `mixtape/placements.toml` in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Skill slug. |
| `on` | `boolean` | Yes | `true` turns it on, `false` turns it off. |
| `scope` | `string` | No | `"private"` (default), `"public"`, or a registered project name. |
| `agent` | `string` | No | Agent ID (e.g. `"claude-code"`, `"codex"`, `"opencode"`, `"pi"`, `"antigravity"`, `"cursor"`, `"gemini-cli"`). Omit for every agent. |

### `set_skill_placement`

Updates a skill's placement exceptions (`agents_off` and/or `only_projects`) in `mixtape/placements.toml` in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Skill slug. |
| `scope` | `string` | No | `"private"` (default), `"public"`, or a registered project name. |
| `agents_off` | `string[]` | No | Agent IDs to switch off (pass `[]` to enable for all agents). |
| `only_projects` | `string[] \| null` | No | For Global skills: restrict to named registered projects, or `null` for global everywhere. |

### `add_skill_from_github`

Imports skills from a public GitHub repository (`owner/repo`, a GitHub URL, or a folder URL). Every file is verified against its git SHA and scanned; a flagged skill or one containing a runnable script is refused (the owner can still add those on the hub's **Add from GitHub** page).

| Argument | Type | Required | Description |
|---|---|---|---|
| `repo` | `string` | Yes | `owner/repo` or a `github.com` URL. |
| `git_ref` | `string` | No | Branch, tag, or commit (defaults to repository default branch). |
| `target` | `string` | No | `"private"` (Global, default) or a registered project name. |
| `names` | `string[]` | No | Specific skill names to import; omit to import every skill found. |

### `upsert_instruction`

Creates or updates Global `AGENTS.md` or a project's `AGENTS.md` / `CLAUDE.md` in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `content` | `string` | Yes | Full markdown content of the instruction file. |
| `scope` | `string` | No | `"global"` (default) or a registered project name. |
| `file` | `string` | No | `"AGENTS.md"` (default) or `"CLAUDE.md"` (project scopes only). |

### `upsert_memory`

Creates or updates a store memory note under `memory/` in the Knowledge repo in one git commit.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Note slug (e.g. `"deploy-notes"` → `memory/deploy-notes.md`) or relative path under `memory/`. |
| `content` | `string` | Yes | Full markdown content (with optional YAML frontmatter). |

### `upsert_hook`

Creates or updates a Global hook (`hook.toml`, `run.sh`, and executable carried script) in `hooks/<name>/` in one git commit. Runs the exact same validation and secret checks as the hub UI.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Hook slug (lowercase `a-z`, `0-9`, single hyphens). |
| `event` | `string` | Yes | One of `"session-start"`, `"user-prompt"`, `"pre-tool-use"`, `"post-tool-use"`, `"stop"`. |
| `script_filename` | `string` | Yes | Plain filename for the carried script inside `hooks/<name>/` (must not be `hook.toml` or `run.sh`). |
| `script_content` | `string` | Yes | Executable script text (must include a `#!` shebang; secrets refused). |
| `description` | `string` | No | One-line description for `hook.toml`. |
| `matcher` | `string \| null` | No | Optional tool matcher for tool events (`pre-tool-use`, `post-tool-use`). |
| `timeout` | `integer \| null` | No | Optional timeout in seconds. |
| `harnesses` | `string[] \| null` | No | Optional list of supporting harness IDs (omit for all supporting harnesses). |
| `machines` | `string[] \| null` | No | Optional list of machine names to restrict the hook to. |

## Artifact tools

These seven tools appear only while [Artifacts](/artifacts/) is on. They act with an agent's narrower powers: an agent may publish, promote a private artifact nobody else can see, and read and answer comments. A publish to an artifact others can see (public, or with a live share link) always lands in **preview** for the owner to promote. Agents can't change visibility, share links or domains, delete or restore artifacts, resolve comments, or turn Artifacts on or off.

There are no cookie tools: [cookie sync](/cookies/) is managed only on the hub and with `mixtaped cookies`.

### `list_artifacts`

Lists the owner's artifacts: each one's slug, title, visibility, live and preview version, and hub links.

- **Arguments:** none (`{}`).

### `read_artifact`

Reads one artifact: its details, its versions (newest first), one version's files (the live one unless `version` is given), the hub links to preview it, and where the read-only copy is on paired machines (`~/.local/share/mixtape/artifacts/<slug>/live`).

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | The artifact's name, such as `"q3-report"`. |
| `version` | `integer` | No | A version number. Default: live, else preview, else the newest. |

### `read_artifact_file`

Reads one text file (HTML, CSS, JS, Markdown, SVG, JSON and the like, at most 1 MiB) of an artifact's version.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | The artifact's name. |
| `path` | `string` | Yes | The file's path in the site, such as `"index.html"`. |
| `version` | `integer` | No | Default: live, else preview, else the newest. |

### `publish_artifact`

Publishes a new version of an artifact (created if new) with its files inline, at most 8 MiB in all. With `base_version`, the files given replace or add to that version's files and `delete_paths` drops some; without it, the files given are the whole version. Use relative links between files. The answer has the hub links to give the user. Text that looks like a key, token or password refuses the publish.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | 1–50 of `a-z`, `0-9` and single hyphens. |
| `files` | `array` | Yes | `{ "path": "index.html", "content": "...", "encoding": "utf8" }` items. `encoding` is `"utf8"` (default) or `"base64"` for images and other binary files. |
| `title` | `string` | No | The artifact's title. |
| `message` | `string` | No | What changed in this version. |
| `base_version` | `integer` | No | Start from this version's files. |
| `delete_paths` | `string[]` | No | Paths of the base version to leave out. |
| `target` | `string` | No | `"live"` (default) or `"preview"`. Public or shared artifacts always get `"preview"`. |

### `promote_artifact`

Makes a version of a private artifact live, or rolls back to an older one. An agent can't promote an artifact others can see; the owner does that in the hub.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | The artifact's name. |
| `version` | `integer` | Yes | The version to make live. |

### `list_artifact_comments`

Lists the comments on an artifact (the owner's review notes), optionally for one version or only those not resolved yet. Address them in a new version, then answer with `reply_artifact_comment`.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | The artifact's name. |
| `version` | `integer` | No | Only comments on this version. |
| `unresolved_only` | `boolean` | No | Only comments not resolved yet. |

### `reply_artifact_comment`

Replies to a comment on an artifact, such as "Fixed in v4". Only the owner resolves comments, so `resolve` is refused for agents.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | The artifact's name. |
| `comment_id` | `string` | Yes | The comment to answer. |
| `body` | `string` | Yes | The reply. |
| `resolve` | `boolean` | No | Refused for agents. |
