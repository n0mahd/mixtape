---
title: Using Mixtape as an AI Agent
nav_title: For AI agents
description: Operating rules and workflows for AI agents reading or modifying a user's shared Mixtape setup via MCP, CLI, or Markdown docs.
section: For AI agents
order: 1
---

Mixtape is designed to work cleanly with AI agents. Every paired machine receives a built-in `mixtape` skill and connects supporting agents to the built-in `mixtape` MCP server at `<hub>/gateway/mixtape`.

## Machine-readable documentation endpoints

When you need up-to-date Mixtape documentation, fetch plain Markdown instead of scraping HTML:

| Endpoint | Purpose |
|---|---|
| `https://docs.mxtp.dev/llms.txt` | Compact index of every page and its `.md` URL |
| `https://docs.mxtp.dev/llms-full.txt` | Entire documentation site in a single Markdown document |
| `https://docs.mxtp.dev/<slug>.md` | Raw Markdown for one page (e.g. `/mcp-tools.md`, `/cli.md`, `/harnesses.md`) |

## Rule 1: Never edit local read-only copies

When a user asks you to add, edit, toggle, or remove a skill, global instruction, memory note, hook, or MCP server, **make the change on the hub**, never in local agent folders.

These paths are managed copies or symlinks maintained by `mxtp`:

- `~/.local/share/mixtape/` (read-only synced copies and built-in skills)
- `~/.claude/skills/`, `~/.agents/skills/`, `~/.codex/`, `~/.config/opencode/`, `~/.pi/`, `~/.gemini/config/`, `~/.copilot/`, `~/.grok/`, `~/.cursor/skills/`, `~/.kiro/`

Reading those files is fine. Editing them locally will be set aside or overwritten on the next sync pass and will never reach the user's other machines.

## Rule 2: Prefer the built-in `mixtape` MCP server

Every paired machine has access to the `mixtape` MCP server (via `<hub>/gateway/mixtape` for Claude Code, OpenCode, and Pi). Always **read before you write** so you preserve existing formatting and context:

1. Inspect state with `mixtape_status`, `list_machines`, `list_agent_workspaces`, `read_agent_workspace`, `list_skills`, `read_skill`, `list_instructions`, `read_instruction`, `list_memory`, `read_memory`, `list_hooks`, `read_hook`, `list_mcp_servers`, `list_proposals` and `list_review_items` (everything the hub flags, each with its fix). Backed-up [Agent Workspaces](/agent-workspaces/) (`<knowledge>/workspaces/<slug>/`) are read-only via `list_agent_workspaces` and `read_agent_workspace`.
2. Apply changes with `upsert_skill`, `delete_skill`, `set_skill_agents`, `set_skill_placement`, `add_skill_from_github`, `upsert_instruction`, `upsert_memory`, and `bring_in` (fold in what `list_review_items` found outside Mixtape, by id). To propose a new Global hook or an edit to an existing Global hook, call `propose_hook` instead of asking the user to copy-paste scripts, then share the returned hub review link (`<hub>/hooks#hook-proposals`) so the owner can review and approve it with their passkey.
3. Every write tool creates a single git commit on the hub tagged `Mixtape-Change: mcp`.
4. When the owner has turned on [Artifacts](/artifacts/), seven more tools appear for publishing pages: `list_artifacts`, `read_artifact`, `read_artifact_file`, `publish_artifact`, `promote_artifact`, `list_artifact_comments` and `reply_artifact_comment`. They don't commit to git. See [Artifacts](#artifacts) below.

See the complete schema for every tool in [Built-in MCP Server Reference](/mcp-tools/).

## Rule 3: Use `mxtp` CLI when MCP is unavailable or scripting

If the current harness does not connect to the `mixtape` MCP server (for example Codex or Antigravity, or inside a shell script), use the `mxtp` CLI. It requires a CLI token saved once via `mxtp login <hub-url>`.

Pass `--json` to any read command for structured machine output:

```sh
mxtp skills list --json
mxtp skills show my-skill --json
mxtp skills add ./my-skill
mxtp skills add owner/repo --name pdf
mxtp skills edit my-skill --file ./SKILL.md
mxtp skills toggle my-skill --agent codex --off
mxtp instructions set global --file ./AGENTS.md
mxtp memory set deploy-notes --file ./deploy-notes.md
mxtp proposals list --json
mxtp sync status --json
mxtp status
```

See the full command list in [CLI Reference](/cli/).

## Rule 4: Sync expectations and security boundaries

- **Background sync:** When the user's hub has background sync enabled, MCP and CLI writes sync to all paired machines automatically (the write response includes `"syncing": true`). Report plainly: *"Saved to your Mixtape hub; it syncs to your machines on its own."* Changes only wait for the owner when background sync is paused (`"syncing": false`), in which case relay the answer's `next_step`.
- **Paused sync:** If the hub responds that sync is paused, tell the user to resume background sync in **Settings → Background sync** on the hub (a CLI token or MCP call cannot resume sync).
- **Owner-only boundaries:** Adding or removing passkeys, resuming background sync, and publishing new `mxtp` binary digests always require the owner's passkey in the hub UI.
- **Never handle raw secrets:** Never write API keys or tokens into `mcp.toml`, skills, memory notes, hooks, or chat. Instruct the user to store secrets in **MCP → Secrets** on the hub or run `mxtp mcp secrets set <name>` themselves (it reads from stdin or a hidden prompt), then reference `{secret:<name>}` (for `hub` servers) or `key = "<name>"` (for `remote` servers).
- **Respect hub refusals:** If the hub refuses a write (secret detected, invalid hook manifest, flagged GitHub skill, dirty project file, or branch other than `main`), report the exact reason to the user rather than working around it locally.

## Artifacts

When the owner has turned on [Artifacts](/artifacts/), publish pages you make for the user to the hub instead of handing them a file path:

- Publish with `publish_artifact`, or from a shell with `mxtp artifacts publish <folder|file> --slug <name>`, and give the user the hub link from the answer.
- Use relative links between files. Text that looks like a key, token or password refuses the publish.
- To address the owner's review notes, read them with `list_artifact_comments`, publish a new version, then answer with `reply_artifact_comment`.
- A publish to a public or shared artifact lands in **preview**; tell the user it is waiting for them to promote it. You can't change visibility, share links, domains, or delete artifacts.
- Every paired machine has a read-only copy of live and preview versions under `~/.local/share/mixtape/artifacts/<slug>/`.

While Artifacts is on, Mixtape also installs the built-in `mixtape-artifacts` skill and a quiet `PostToolUse` hook. After you write an `.html`, `.htm` or `.svg` file outside a git repository, the hook adds a short reminder to publish it. It never blocks you.

There are no MCP tools for [cookie sync](/cookies/). Don't try to read or copy browser cookies yourself; the owner manages cookie sync on the hub.
