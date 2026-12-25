---
title: Built-in MCP Server Reference
nav_title: MCP tools reference
description: Complete input schemas and behaviour for every tool on Mixtape's built-in MCP server (/gateway/mixtape).
section: For AI agents
order: 2
---

Every Mixtape hub exposes a built-in Streamable HTTP MCP server at `<hub>/gateway/mixtape` (for paired machines authenticating with their per-machine gateway token directly over HTTP or over local stdio via `mxtp mcp-stdio` for desktop apps such as Claude Desktop with zero public tunnel required) and `<hub>/mcp` (for cloud chat apps over OAuth 2.1 with passkey consent; see [Remote MCP for cloud chat apps](/mcp/#remote-mcp-for-cloud-chat-apps-mcp-over-oauth-21)). Every write tool commits to git on the hub (`Mixtape-Change: mcp`) and syncs automatically while background sync is on (read-only OAuth grants hide and refuse all write tools). The [artifact tools](#artifact-tools) are the exception: artifacts live on the hub outside git.

## Chat context: `initialize` instructions, Prompts, and Resources

In addition to tools, both `/gateway/mixtape` and `/mcp` declare `prompts` and `resources` capabilities so chat apps such as Claude Desktop and ChatGPT Desktop receive your shared instructions, skills, and memory automatically from message #1:

- **`initialize` `instructions`:** returns a bounded (max 12 KiB) context block combining concise Mixtape tool guidance (tailored to read/write vs read-only `mixtape:read` scope), your clean Global Instructions (`AGENTS.md`, automatically omitted if a secret-shaped line is detected), and a compact index of enabled global skills and memory notes.
- **MCP Prompts (`prompts/list`, `prompts/get`):** exposes every enabled global Mixtape skill as a named prompt whose `prompts/get` response returns the skill's `SKILL.md` as a `user` text message.
- **MCP Resources (`resources/list`, `resources/read`):** exposes `mixtape://instructions/global`, `mixtape://skills/<name>` (enabled global skills), and `mixtape://memory/<name>` (store memory notes) with `mimeType: "text/markdown"`.

All `prompts/*` and `resources/*` calls are recorded in the gateway activity log with method and verdict only — never URI, arguments, or content.

## Read tools

### `mixtape_status`

Returns a summary of the Mixtape hub: counts of skills, instructions, memory notes, hooks, MCP servers, paired machines, unsent changes, pending review items, and hub URL.

- **Arguments:** none (`{}`).

### `list_machines`

Lists paired and tracked machines, their last reported applied update, harness counts, gateway token state, and reported machine faults.

- **Arguments:** none (`{}`).

### `list_agent_workspaces`

Lists connected external agent workspaces (`<knowledge>/workspaces/<slug>/`) with their provider, sync mode, file counts, and sync state (never secret values). Permitted under read-only `mixtape:read` OAuth scope.

| Argument | Type | Required | Description |
|---|---|---|---|
| `provider` | `string` | No | Filter by `"all"` (default), `"openbot"`, `"grokbot"`, `"muse"`, or `"dot"`. |

### `read_agent_workspace`

Reads an external agent workspace's metadata, sync state, and file listing — or one specific file inside `<knowledge>/workspaces/<slug>/` (supports `openbot`, `grokbot`, `muse`, and `dot`; never secret values). Permitted under read-only `mixtape:read` OAuth scope.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | Agent workspace slug (lowercase letters, digits, single hyphens). |
| `file` | `string` | No | Optional workspace-relative file path (e.g. `"INSTRUCTIONS.md"`, `"memory/notes.md"`, `"routines/daily.md"`, `"mcp-servers.md"`, `"skills.md"`). Omit to return metadata, sync state, and file listing. |

### `list_discovered_agents`

Lists unimported external agents auto-discovered across paired machines (bounded metadata and aggregate counts only; zero prompt/memory bodies or credentials). Permitted under read-only `mixtape:read` OAuth scope.

| Argument | Type | Required | Description |
|---|---|---|---|
| `provider` | `string` | No | Filter by `"all"` (default), `"openbot"`, `"grokbot"`, `"muse"`, or `"dot"`. |
| `machine` | `string` | No | Optional paired machine name filter. |

### `preview_agent_migration`

Previews a read-only cross-platform migration plan for a connected external agent workspace, returning exact/adapted/relink compatibility buckets, secret blocks, relink notices, and a deterministic `plan_hash` without modifying any files. Permitted under read-only `mixtape:read` OAuth scope. (Applying migrations, probing remote endpoints, changing sync modes, and executing pushes are owner-only and never exposed on Core MCP.)

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | Source agent workspace slug. |
| `target` | `string` | Yes | Destination platform: `"openbot"`, `"grokbot"`, `"muse"`, `"dot"`, or `"mixtape-global"`. |
| `mode` | `string` | No | Migration mode: `"copy"` (default) or `"move"`. |
| `target_slug` | `string` | No | Optional target workspace slug (for agent platform targets). |
| `display_name` | `string` | No | Optional target display name. |
| `machine` | `string` | No | Optional target machine name. |
| `categories` | `string[]` | No | Optional subset of `"instructions"`, `"skills"`, `"memory"`, `"routines"`, `"mcp"` (defaults to all). |

### `list_routines`

Lists backed-up global routines (`<knowledge>/routines/<slug>/`) and external agent workspace routines (`<knowledge>/workspaces/<agent>/routines/*.md`) with schedule metadata, scanner flags, and sync status (never secret values). Permitted under read-only `mixtape:read` OAuth scope.

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | Filter by `"all"` (default), `"global"`, or `"agent:<slug>"`. |
| `source` | `string` | No | Filter by `"all"` (default), `"t3"`, `"openbot"`, or `"manual"`. |

### `read_routine`

Reads a backed-up global routine (`routine.toml` metadata, `PROMPT.md`, optional `gate.sh` clearly marked as a non-executable `0644` backup, and content-scanner flags) or an agent workspace routine (`<knowledge>/workspaces/<agent>/routines/<slug>.md`). Never returns raw credentials. Permitted under read-only `mixtape:read` OAuth scope.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | Routine slug (or filename stem for an agent workspace routine). |
| `agent` | `string` | No | Optional agent workspace slug to read `<knowledge>/workspaces/<agent>/routines/<slug>.md`. |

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

Lists all hooks managed by Mixtape (Global and project hooks) with their `mode` (`"standard"` or `"custom"`), `event` (standard) or `events` (custom), matcher, harnesses, and machine limits.

| Argument | Type | Required | Description |
|---|---|---|---|
| `scope` | `string` | No | `"all"` (default), `"global"`, or a registered project name. |

### `read_hook`

Reads a hook's `mode`, `event` or `events`, `enabled` state, `hook.toml`, `run.sh`, and any carried script files inside its folder.

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Hook slug (lowercase letters, digits, single hyphens). |
| `scope` | `string` | No | `"global"` (default) or a registered project name. |

### `list_mcp_servers`

Lists configured MCP servers (`local`, `hub`, `remote`, and the built-in `mixtape` server) and keystore key names (never key values).

- **Arguments:** none (`{}`).

### `list_review_items`

Lists everything the hub flags, each item with its fix: Home's To review (active content-scanner flags as read-only `content-flag` entries, store problems, notices), what sits outside Mixtape on the hub's machine (skills, Claude Code notes, hooks, MCP servers), hooks that run a script outside Mixtape, MCP servers set up twice, machines' faults and machines' waiting proposals. Never file contents or key values.

- **Arguments:** none (`{}`).
- **Each item:** `id` (set only when `bring_in` can fix it), `kind`, `title`, `fix` and `how`, plus `machine`, `agent`, `file`, `href` or `path` where they apply. `fix` is one of:
  - `"bring_in"`: call `bring_in` with the item's `id`.
  - `"on_machine"`: do what `how` says on the machine named, by hand. A `mcp-duplicate` (a server in Mixtape that an agent's own config also holds) is fixed by removing the hand-made entry there; Mixtape writes its own copy.
  - `"tool"`: fix it with the other write tools (a store problem at `path`).
  - `"owner"`: pass `how` (a hub link and why) to the owner: a server whose config holds a key, a skill that clashes with Mixtape's, any staged hook proposal, or anything the content scanner flags (`content-flag`, which only the owner can edit or dismiss on the hub).

### `list_proposals`

Lists pending proposals waiting for the owner on the hub (machine notes/skills/edits and agent-staged hook proposals): id, kind, provenance, destination, and scanner flags. Never returns raw file contents; the owner reviews and approves or rejects them on the hub (hook proposals always require owner passkey confirmation).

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
| `automated` | `boolean` | No | Set `true` in automated background flows (such as Dreaming with **Skills = On**). Enforces Decision 0109's clean Markdown-only boundary: auto-applies only clean `.md` files with zero scanner flags, and automatically falls back to staging an owner-reviewed proposal on `/proposals` when scripts, non-Markdown files, scanner warnings, or public skills are involved. |
| `summary` | `string` | No | Optional short rationale attached if an automated skill write falls back to staging an owner-reviewed proposal. |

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
| `agent` | `string` | No | Agent ID (e.g. `"claude-code"`, `"codex"`, `"open-code"`, `"pi"`, `"antigravity"`, `"cursor"`, `"copilot"`). Omit for every agent. |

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

### `backup_agent_workspace`

*(Write — requires `mixtape:write` or a paired machine gateway token; hidden from `tools/list` and refused under read-only `mixtape:read` OAuth scope.)* Backs up an **OpenAI Dot** agent workspace's Markdown files into `<knowledge>/workspaces/<slug>/` in one atomic git commit (`Mixtape-Change: mcp`) and updates the workspace's out-of-git sync metadata.

- **Provider isolation:** Creates a `provider = "dot"` (`mode = "backup"`) workspace on first call. If `slug` already exists with a non-Dot provider (`openbot`, `grokbot`, or `muse`), the call is refused cleanly so another platform's workspace is never overwritten.
- **Zero secrets in git:** Runs Mixtape's secret detector and content scanner across every submitted file before touching disk or git. If any file contains a secret-shaped line, token, or private key, the entire call is rejected naming only the offending relative path (never echoing or logging secret values). Non-secret content-scanner warnings are returned in `scanner_warnings` and surfaced normally on `/agents`.

| Argument | Type | Required | Description |
|---|---|---|---|
| `slug` | `string` | Yes | Agent workspace slug (lowercase `a-z`, `0-9`, single hyphens). |
| `files` | `array` | Yes | Non-empty array (1–500 entries) of `{ "path": "...", "content": "..." }` UTF-8 Markdown files (max 512 KiB each, 8 MiB total). Allowlisted paths: `INSTRUCTIONS.md`, `memory/*.md`, `routines/*.md`, `skills.md`, and `mcp-servers.md` (no path traversal, dotfiles, or `workspace.toml`). |
| `display_name` | `string` | No | Optional human-friendly display name for the Dot workspace. |
| `replace_missing` | `boolean` | No | Defaults to `false` (incremental push preserves untouched notes). Set `true` to remove previously backed-up Markdown files omitted from this snapshot. |

### `bring_in`

Folds items from `list_review_items` into Mixtape by id: outside skills, instructions (`instruction:<agent>`), project and Global stray notes (`note:<project>/<file>`, `stray-note:<folder>/<file>`), local MCP servers, and clean non-replacing non-hook proposals commit directly in as few commits as possible (one for the knowledge repo's files, one for `mcp.toml`, one per proposal; background sync sends them to every machine). Hub-local outside hooks (`hook:*`) and hook script repairs (`hook-script:*`) are never committed live by an agent — `bring_in` validates them through Mixtape's hook checks and stages each one as a non-executable `Kind::Hook` proposal in `<state_dir>/proposals.json` (mode `0600`, out of git) for owner passkey review at `/hooks#hook-proposals`. Scanner-flagged, secret-holding, script-bearing skill, or replacing proposals are always refused for agents and left for owner passkey review (decision 0109).

| Argument | Type | Required | Description |
|---|---|---|---|
| `ids` | `string[]` | One of | Ids from `list_review_items`, such as `"mcp:browser"`, `"skill:pdf"`, `"instruction:codex"`, `"note:shop/deploy.md"`, `"stray-note:-tmp-app/MEMORY.md"`, `"hook:check"`, `"hook-script:guard"` (at most 200). |
| `all` | `boolean` | One of | `true` acts on every item whose `fix` is `"bring_in"`. |

Answers `brought_in` (directly committed ids), `staged_proposals` (hook proposals staged for owner passkey review, with `status: "pending_owner_review"` and `review_url` at the top level whenever hooks were staged), `left` (`{ id, why }` for each item that stayed: gone, flagged by the content scanner, holding a key, a waiting hook proposal, or refused), `commits`, and `syncing`. Agents cannot commit live hooks directly or self-approve hook proposals (decision 0109); use `propose_hook` or `bring_in` to stage a hook for owner passkey review.

### `propose_edit`

Stages a reviewable create or edit proposal for a **memory note** (`memory/...`), **instruction file** (Global `AGENTS.md` or a registered project's `AGENTS.md` / `CLAUDE.md`), or **skill** (`private`, `public`, or registered project) outside git in `<state_dir>/proposals.json` (mode `0600`, capped at 20 open agent proposals) for explicit owner approval on `/proposals`. Never commits or syncs until the owner approves it; agents can never self-approve agent-staged proposals via `bring_in`. Records per-file SHA-256 base hashes so unrelated commits in the same repository (such as automated memory notes) never falsely mark an instruction or skill proposal stale, and renders a unified diff on `/proposals`. Refused under read-only OAuth scope (`mixtape:read`).

| Argument | Type | Required | Description |
|---|---|---|---|
| `target` | `string` | Yes | `"memory"`, `"instruction"`, or `"skill"`. |
| `summary` | `string` | Yes | Short single-line rationale explaining what changed and why (max 500 characters, shown on `/proposals`). |
| `name` | `string` | Conditional | Required for `"memory"` (note slug or path under `memory/`) and `"skill"` (skill slug). Unused for `"instruction"`. |
| `scope` | `string` | No | For `"instruction"`: `"global"` (default) or a registered project slug. For `"skill"`: `"private"` (default), `"public"`, or a registered project slug. |
| `file` | `string` | No | For `"instruction"`: `"AGENTS.md"` (default) or `"CLAUDE.md"` (project scopes only). For `"skill"`: relative file path inside the skill folder (defaults to `"SKILL.md"`). |
| `content` | `string` | Conditional | Full UTF-8 text of the target file (or `SKILL.md` for a skill). |
| `files` | `array` | No | For `"skill"`: up to 50 supporting UTF-8 text files (`{ "path": "references/guide.md", "content": "..." }`, max 256 KiB each, never executable). |

Secrets in any file or `summary` and auto-starting skill files are hard-refused. Content-scanner warnings are returned in `scanner_warnings` and displayed prominently on `/proposals`. Returns `proposal_id`, `status: "pending_owner_review"`, `action` (`"create"` or `"edit"`), `goes_to`, `files`, `summary`, `scanner_warnings`, and `review_url` (`<hub>/proposals`).

### `propose_hook`

Stages a new Global hook or a proposed edit to an existing Global hook in `<state_dir>/proposals.json` (mode `0600`, out of git, non-executable) for explicit owner passkey review on the hub. Never commits to git, never writes to `hooks/<name>/`, never sets execute bits on disk, and never syncs to paired machines until the owner clicks **Approve & Enable** or **Approve Paused** with passkey confirmation. Refused under read-only OAuth scope (`mixtape:read`).

| Argument | Type | Required | Description |
|---|---|---|---|
| `name` | `string` | Yes | Hook slug (lowercase `a-z`, `0-9`, single hyphens). If `hooks/<name>` already exists, stages an edit proposal with a diff against the live hook. |
| `mode` | `string` | No | `"standard"` (default, single event) or `"custom"` (code-backed hook receiving `MIXTAPE_HOOK_EVENT` across 1–5 events). |
| `event` | `string` | When standard | Standard-mode lifecycle event: `"session-start"`, `"user-prompt"`, `"pre-tool-use"`, `"post-tool-use"`, or `"stop"`. Omit when `mode` is `"custom"`. |
| `events` | `string[]` | When custom | Custom-mode lifecycle events (1 to 5 unique event IDs; tool events are optional). Omit when `mode` is `"standard"`. |
| `script` | `string` | One of | Full text of the hook script (`run.sh`, or the existing hook's run file when editing). Must start with `#!` and stay under 64 KiB. |
| `run_sh` | `string` | One of | Alias for `script`. |
| `scope` | `string` | No | `"global"` (default). Project hooks are edited directly in `<project>/.agents/hooks/`. |
| `description` | `string` | No | One-line description of what the hook does. |
| `matcher` | `string` | No | Tool matcher (only valid when `"pre-tool-use"` or `"post-tool-use"` is configured). |
| `timeout` | `integer` | No | Timeout in seconds (`1`–`3600`). |
| `harnesses` | `string[]` | No | Allowlisted hook harness IDs (e.g. `["claude-code", "codex", "antigravity", "copilot"]`); omit for all supporting harnesses. |
| `machines` | `string[]` | No | Restrict to named machines; omit for every machine. |
| `files` | `array` | No | Up to 20 carried helper files (`{ "path": "helper.py", "content": "...", "executable": false }`), plain relative paths, UTF-8 text, `<= 64 KiB` each, no secrets. |

Secrets in any field, script, or helper file are hard-refused. Content-scanner warnings are returned in `scanner_warnings` and displayed prominently on the owner's review card (agents cannot dismiss flags). Returns `proposal_id`, `status: "pending_owner_review"`, `review_url` (`<hub>/hooks#hook-proposals`), and `proposals_url` (`<hub>/proposals`).

## Artifact tools

These seven tools appear only while [Artifacts](/artifacts/) is on. They act with an agent's narrower powers: an agent may publish, promote a private artifact nobody else can see, and read and answer comments. A publish to an artifact others can see (public, or with a live share link) always lands in **preview** for the owner to promote. Agents can't change visibility, share links or domains, delete or restore artifacts, resolve comments, or turn Artifacts on or off.

There are no cookie tools: [cookie sync](/cookies/) is managed only on the hub and with `mxtp cookies`.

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

## Live Work Board tools

These five tools expose the hub's [Live Work Board](/board/) over MCP. All returned snapshots and thread contexts are redacted before storage and delivery. The three read tools (`board_status`, `board_read_context`, `board_actions`) are permitted under read-only OAuth scope (`mixtape:read`). The two write tools (`board_reply`, `board_workflow_action`) require write access (`mixtape:write` or a paired machine gateway token), are audited in the gateway log, refuse secret-shaped payloads, and strictly honor each machine's `board_remote_actions` opt-in (`remote_actions_enabled = true` in `client.toml`).

### `board_status`

*(Read-only — allowed under `mixtape:read`.)* Returns the redacted cross-machine Live Work Board snapshot: `machines`, `projects`, `threads` (including pull requests, blockers, previews, and `context_ref`), `waiting_on_you` (with choices and workflow wait metadata), `workstreams`, `recent_done`, and `recent_results`.

| Argument | Type | Required | Description |
|---|---|---|---|
| `machine` | `string` | No | Filter by machine ID or name (case-insensitive). |
| `project` | `string` | No | Filter by project ID, title, or repo name (case-insensitive). |

### `board_read_context`

*(Read-only — allowed under `mixtape:read`.)* Reads a redacted multi-turn `ThreadContext` excerpt by `sha256` digest or `thread_id`. Auto-resolves `machine_id` and/or `sha256` from the board snapshot when unambiguous; fails cleanly if missing or ambiguous across multiple machines.

| Argument | Type | Required | Description |
|---|---|---|---|
| `sha256` | `string` | One of | 64-character hex SHA-256 context digest. |
| `thread_id` | `string` | One of | T3 thread ID whose latest `context_ref` should be read. |
| `machine_id` | `string` | No | Machine ID to disambiguate when a thread or digest appears on multiple machines. |

### `board_actions`

*(Read-only — allowed under `mixtape:read`.)* Lists `pending`, `claimed`, and `recent_results` remote Live Work Board actions, pruning expired leases and queued actions accurately.

| Argument | Type | Required | Description |
|---|---|---|---|
| `machine_id` | `string` | No | Optional machine ID filter. |

### `board_reply`

*(Write — requires `mixtape:write` or paired machine gateway token.)* Queues a `reply_thread` remote action targeting a T3 Code thread. Refuses any message containing secrets or credentials and rejects machines where `remote_actions_enabled` is `false`.

| Argument | Type | Required | Description |
|---|---|---|---|
| `thread_id` | `string` | Yes | Target T3 thread ID. |
| `message` | `string` | Yes | Reply message text (secrets refused). |
| `machine_id` | `string` | No | Target machine ID; auto-resolved from the board snapshot when unambiguous. |

### `board_workflow_action`

*(Write — requires `mixtape:write` or paired machine gateway token.)* Queues a typed workflow action (`signal_workflow`, `resume_workflow`, or `withdraw_workflow`) on a machine with `remote_actions_enabled = true`. Refuses secret-shaped payloads and validates all IDs and RFC 8259 JSON payloads strictly.

| Argument | Type | Required | Description |
|---|---|---|---|
| `action` | `string` | Yes | `"signal_workflow"`, `"resume_workflow"`, or `"withdraw_workflow"`. |
| `workflow_run_id` | `string` | Yes | Target workflow run ID. |
| `wait_name` | `string` | Conditional | Required for `signal_workflow`; optional for `withdraw_workflow` when unambiguous in the board snapshot. |
| `value_json` | `string` | Conditional | RFC 8259 JSON payload for `signal_workflow` (mutually exclusive with `message`). |
| `message` | `string` | Conditional | Plain-text payload for `signal_workflow` (JSON-encoded as a string) or withdrawal reason alias for `withdraw_workflow`. |
| `reason` | `string` | No | Optional withdrawal reason for `withdraw_workflow`. |
| `machine_id` | `string` | No | Target machine ID; auto-resolved from the board snapshot when unambiguous. |
