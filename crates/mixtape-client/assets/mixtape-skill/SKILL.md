---
name: mixtape
description: Manage the user's shared Mixtape setup — add or update skills, instructions, memory notes, hooks, MCP servers, check synced machines, fix what the hub flags (duplicate MCP servers, hooks that run scripts outside Mixtape, machine faults) and bring in skills, MCP servers, hooks and notes found outside Mixtape, directly on the Mixtape hub rather than editing local read-only copies.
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
- `list_review_items`: everything the hub flags, each with its fix (see section 3)

Write (each call is one git commit on the hub):

- New or changed skill: `upsert_skill` with `name`, the full `SKILL.md` as `content`, and
  optional `files`; `scope` is `private` (Global, the default) or a project name
- Skill from GitHub: `add_skill_from_github` with `repo` (`owner/repo` or a URL) and
  optional `names`, `git_ref`, `target`; the hub checks every file before it commits
- Remove: `delete_skill`. Turn on or off for one agent: `set_skill_agents` (`name`,
  `agent`, `on`). Limit to projects: `set_skill_placement` with `only_projects`
- Memory note: `upsert_memory` (`name` such as `deploy-notes`, full `content`)
- Instructions: `upsert_instruction` (`scope` `global` or a project, `file`, `content`)
- Hooks: you can't write one (every machine runs it). `bring_in` those the hub found
  outside Mixtape (section 3); for a new one, send the user to the hub's Hooks page.
- The hub refuses a write holding a secret or text its content scanner flags (overriding
  instructions, sending secrets out, download-and-run, hidden characters), and files you
  write are never executable. Report the refusal, never work around it locally.

## 3. Fix what the hub flags; fold in what's outside Mixtape

For "fix my Mixtape issues", onboarding a machine, duplicate MCP servers or hooks pointing
outside Mixtape: call `list_review_items`, act on each item's `fix`, report, list again.
- `bring_in`: call `bring_in` with the `id`s (or `all: true`). The hub copies what it
  found itself, byte for byte, never what you send; `left` says why anything stayed.
- `on_machine`: do `how` on the machine named, such as removing a hand-made duplicate MCP
  entry (back up first; Claude Code: `claude mcp remove <name> -s user`). Never remove
  an entry marked `mixtape`. If that machine isn't yours, tell the user which and where.
- `tool`: fix it with the write tools above. `owner`: give the user `how`; keys move into
  Secrets only through the owner's own Import.

## 4. The `mixtaped` CLI

For terminal commands or scripts, after `mixtaped login <hub-url>` once (`--json` to parse):

    mixtaped skills list --json
    mixtaped skills add ./my-skill            # or: mixtaped skills add owner/repo --name pdf
    mixtaped skills toggle pdf --agent codex --off
    mixtaped memory set deploy-notes --file notes.md
    mixtaped instructions set global --file AGENTS.md
    mixtaped mcp secrets set search-api-key   # reads the value from stdin or a hidden prompt
    mixtaped sync status
    mixtaped status                           # this machine: pairing and pending changes

## 5. Security and sync

- Your writes commit on the hub and **sync to the owner's machines in the background**
  once the owner turns background sync on (the answer says `"syncing": true`): "Saved to
  your Mixtape hub; it syncs to your machines on its own." Paused: resume it on Settings.
- A new passkey list or a new `mixtaped` build always waits for the owner's own passkey.
- Never put an API key or token in `mcp.toml`, a skill, a hook or git. Ask the user to
  store it under **MCP → Secrets** on the hub (or `mixtaped mcp secrets set <name>`) and
  reference it as `{secret:<name>}`. Never ask the user to paste a secret into chat.
- Cookies (when on): `mixtaped cookies status|doctor|launch` here; never read or print cookie
  values. Turning it on, Keep and Revoke all are the owner's, on the hub.
- Artifacts (when on): publish a page with `publish_artifact` or `mixtaped artifacts
  publish`, then give the user the hub link; on a public or shared one it lands in preview.

## 6. Full documentation

For setup, tool schemas, CLI flags, harness paths or troubleshooting, fetch Markdown from
`https://docs.mixtapeai.dev/llms.txt` (or `/mcp-tools.md`, `/cli.md`, `/llms-full.txt`).
