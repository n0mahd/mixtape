---
name: mixtape
description: Manage the user's shared Mixtape setup — add or update skills, instructions, memory notes, hooks, MCP servers, check synced machines, fix what the hub flags (duplicate MCP servers, hooks that run scripts outside Mixtape, machine faults) and bring in skills, MCP servers, hooks and notes found outside Mixtape, directly on the Mixtape hub rather than editing local read-only copies.
---

# Mixtape

Mixtape keeps this user's agent setup (skills, `AGENTS.md` instructions, memory notes,
hooks, MCP servers) in one hub and links it into every agent on every paired machine.
When the user asks you to add, change or remove any of these, change it **on the hub**.

## 1. Write to the hub, never to local agent folders

Managed copies or links — local edits are overwritten or set aside on the next sync and
never reach other machines: `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/`,
`~/.config/opencode/`, `~/.pi/`, other agents' skill/hook/instruction files, and
`~/.local/share/mixtape/` (synced sources and this skill). Read them freely; change them
only via the `mixtape` MCP server or the `mxtp` CLI.

## 2. The `mixtape` MCP server (preferred)

Every paired machine has a `mixtape` MCP server (bridged to Claude Desktop via `mxtp mcp-stdio`,
and reachable from cloud chat apps at `<hub>/mcp` over OAuth 2.1, with skill prompts and `mixtape://` resources). Read before writing:

- `mixtape_status`, `list_machines`: the hub, its counts and the synced machines
- `list_skills`, `read_skill`; `list_instructions`, `read_instruction`; `list_memory`,
  `read_memory`; `list_hooks`, `read_hook`; `list_mcp_servers`; `list_proposals`
- `list_review_items`: everything the hub flags, each with its fix (see section 3)

Write (each call is one git commit on the hub):

- Skill: `upsert_skill` (`name`, full `SKILL.md` `content`, optional `files`, `scope`
  `private`/project, `automated: true` for clean-Markdown-only auto-apply with proposal
  fallback); `add_skill_from_github`; `delete_skill`; `set_skill_agents`; `set_skill_placement`
- Memory / instructions: `upsert_memory` (`name`, `content`); `upsert_instruction`
  (`scope` `global`/project, `file`, `content`); `propose_edit` (stage owner-reviewed
  memory, instruction, or skill diffs without committing — agents cannot self-approve)
- Hooks: use `propose_hook` for new/edited Global hooks (never ask the user to copy-paste
  scripts) and `bring_in` for outside hooks — both stage proposals for passkey approval.
- Secrets & scanner: the hub refuses writes holding a secret or scanner-flagged text
  (instruction overrides, exfiltration, download-and-run, hidden chars), and agent writes
  are never executable. Report refusals; never work around them locally.

## 3. Fix what the hub flags; fold in what's outside Mixtape

For "fix my Mixtape issues", onboarding a machine, duplicate MCP servers or hooks pointing
outside Mixtape: call `list_review_items`, act on each item's `fix`, report, list again.
- `bring_in`: call `bring_in` with `ids` (or `all: true`). The hub copies what it found
  itself, byte for byte, never what you send; `left` says why anything stayed.
- Refused skill or note (secret or scanner flag in `bring_in` / `upsert_skill`):
  1. Inspect locally without echoing the secret in chat; propose stripping the secret
     (use an env var, or `{secret:<name>}` in `mcp.toml`) or trimming a benign flagged snippet.
  2. Offer `request_secret_link` (or `mxtp mcp secrets set <name>`) so the owner moves the
     real secret into **MCP → Secrets** without ever pasting it into chat.
  3. Save or re-import the cleaned skill/note via `upsert_skill` / `upsert_memory` (or
     `bring_in`).
- `on_machine`: do `how` on the machine named, e.g. removing a hand-made duplicate MCP
  entry (back up first; Claude Code: `claude mcp remove <name> -s user`). Never remove an
  entry marked `mixtape`. If that machine isn't yours, tell the user which and where.
- `tool`: fix with the write tools above. `owner`: give the user `how`; MCP keys move into
  Secrets only through the owner's own Import (or `request_secret_link`).

## 4. The `mxtp` CLI

For terminal commands or scripts, after `mxtp login <hub-url>` once (`--json` to parse):

    mxtp skills list --json                # also: mxtp skills outside|import|propose [--allow-tool]
    mxtp skills add ./my-skill            # or: mxtp skills add owner/repo --name pdf
    mxtp skills toggle pdf --agent codex --off    # or: mxtp skills machines pdf --off laptop
    mxtp hooks disable block-force-push   # pause/enable hooks without deleting
    mxtp memory set deploy-notes --file notes.md   # also: mxtp memory outside|import|propose
    mxtp instructions set global --file AGENTS.md  # also: mxtp instructions outside|import|propose
    mxtp mcp secrets set search-api-key   # stdin or hidden prompt; also: mxtp subagents list|outside|import|propose
    mxtp sync status
    mxtp board status [--local] [--json]  # also: mxtp board reply|remote-actions enable|disable
    mxtp status                           # this machine: pairing and pending changes

## 5. Security and sync

- Writes commit on the hub and **sync to machines in the background** once enabled (`"syncing": true`): "Saved to your Mixtape hub; it syncs to your machines on its own." Paused: resume on Settings. New passkeys or `mxtp` builds need a passkey.
- Never put an API key or token in `mcp.toml`, a skill, a hook or git. Use
  `request_secret_link` (or `mxtp mcp secrets set <name>`) for **MCP → Secrets** and
  reference `{secret:<name>}`. Never ask the user to paste a secret into chat.
- Cookies (when on): `mxtp cookies status|discover|doctor|launch`; never read/print values.
- Artifacts (when on): `publish_artifact` or `mxtp artifacts publish|import`, then give the hub
  link (lands in preview on public/shared artifacts).

## 6. Full documentation
Fetch Markdown from `https://docs.mxtp.dev/llms.txt` (`/mcp-tools.md`, `/cli.md`, `/llms-full.txt`).
