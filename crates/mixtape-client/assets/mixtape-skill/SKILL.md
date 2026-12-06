---
name: mixtape
description: Manage the user's shared Mixtape setup — add or update skills, instructions, memory notes, hooks, MCP servers, and check synced machines directly on the Mixtape hub rather than editing local read-only copies.
---

# Mixtape

Mixtape keeps this user's agent setup (skills, `AGENTS.md` instructions, memory notes,
hooks, MCP servers) in one hub and links it into every agent on every paired machine.
When the user asks you to add, change or remove any of these, change it **on the hub**.

## 1. Write to the hub, never to local agent folders

These are managed copies or links. A local edit is overwritten or set aside on the next
sync, and never reaches the user's other machines:

- `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/`, `~/.config/opencode/`, `~/.pi/`
  and other agents' skill, hook and instruction files
- `~/.local/share/mixtape/` (the synced sources and this skill)

Read them freely. To change them, use the `mixtape` MCP server or the `mixtaped` CLI.

## 2. The `mixtape` MCP server (preferred)

Every paired machine has a `mixtape` MCP server. Read before you write:

- `mixtape_status`, `list_machines`: the hub, its counts and the synced machines
- `list_skills`, `read_skill`; `list_instructions`, `read_instruction`; `list_memory`,
  `read_memory`; `list_hooks`, `read_hook`; `list_mcp_servers`; `list_proposals`

Write (each call is one git commit on the hub):

- New or changed skill: `upsert_skill` with `name`, the full `SKILL.md` as `content`, and
  optional `files`; `scope` is `private` (Global, the default) or a project name
- Skill from GitHub: `add_skill_from_github` with `repo` (`owner/repo` or a URL) and
  optional `names`, `git_ref`, `target`; the hub checks every file before it commits
- Remove: `delete_skill`. Turn on or off for one agent: `set_skill_agents` (`name`,
  `agent`, `on`). Limit to projects: `set_skill_placement` with `only_projects`
- Memory note: `upsert_memory` (`name` such as `deploy-notes`, full `content`)
- Instructions: `upsert_instruction` (`scope` `global` or a project, `file`, `content`)
- Hooks are the owner's: a hook is a script every machine runs, so the MCP server can't
  write one. Ask the user to add or change it on the hub's Hooks page.
- The hub refuses a write holding a secret or text its content scanner flags (overriding
  instructions, sending secrets out, download-and-run, hidden characters), and files you
  write are never executable. Report the refusal; the user can make that change themselves.

## 3. The `mixtaped` CLI

Use it when the user wants terminal commands or a script. It needs a CLI token saved
once with `mixtaped login <hub-url>`. Add `--json` to read commands for machine output.

    mixtaped skills list --json
    mixtaped skills add ./my-skill            # or: mixtaped skills add owner/repo --name pdf
    mixtaped skills edit pdf --file SKILL.md
    mixtaped skills toggle pdf --agent codex --off
    mixtaped memory set deploy-notes --file notes.md
    mixtaped instructions set global --file AGENTS.md
    mixtaped mcp secrets set search-api-key   # reads the value from stdin or a hidden prompt
    mixtaped proposals list
    mixtaped sync status
    mixtaped status                           # this machine: pairing and pending changes

## 4. Security and sync

- Your MCP writes and CLI changes are committed on the hub and **sync to the owner's
  machines in the background** once the owner has turned background sync on with their
  passkey (the write's answer says `"syncing": true`). Tell the user plainly: "Saved to
  your Mixtape hub; it syncs to your machines on its own." If sync is paused, the answer
  says so: tell the user to resume it on the hub's Settings.
- A new passkey list or a new `mixtaped` build always waits for the owner's own passkey.
- Never put an API key or token in `mcp.toml`, a skill, a hook or git. Ask the user to
  store it under **MCP → Secrets** on the hub (or `mixtaped mcp secrets set <name>`) and
  reference it as `{secret:<name>}`. Never ask the user to paste a secret into chat.
- If the hub refuses a write, report its reason; don't work around it locally.
- Cookies (when on): `mixtaped cookies status|doctor` here; never read or print cookie
  values. Turning it on, Keep and Revoke all are the owner's, on the hub.
- Artifacts (when on): publish a page with `publish_artifact` or `mixtaped artifacts
  publish`, then give the user the hub link; on a public or shared one it lands in preview.

## 5. Full documentation

When you need full setup steps, MCP tool schemas, CLI flags, harness paths or
troubleshooting, fetch plain Markdown from `https://docs.mixtapeai.dev/llms.txt` (or
`/mcp-tools.md`, `/cli.md`, `/harnesses.md`, `/cookies.md`, `/artifacts.md`, `/llms-full.txt`).
