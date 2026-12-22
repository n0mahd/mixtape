---
title: Instruction Files
nav_title: Instructions
description: Maintain one global AGENTS.md and per-project instruction files linked to each agent's native path without overwriting hand edits.
section: Using Mixtape
order: 2
stripe: instructions
---

Instruction files tell your agents how to behave globally (coding style, preferences, tool habits) and inside specific repositories. Instead of maintaining separate copies of `CLAUDE.md`, `AGENTS.md`, `GEMINI.md`, and `copilot-instructions.md` across every laptop and server, you maintain one global file in your knowledge repo and Mixtape connects every installed agent to it.

## Global instructions

Your global instructions live at `<knowledge>/AGENTS.md`. On every paired machine, `mxtp` connects each installed agent's home instruction path to that single file:

| Agent | How Mixtape connects global `AGENTS.md` |
|---|---|
| **Claude Code** | Adds a single `@<path>` import line inside `~/.claude/CLAUDE.md`, keeping any other lines you wrote yourself. |
| **Codex** | Symlinks `~/.codex/AGENTS.md` |
| **OpenCode** | Symlinks `~/.config/opencode/AGENTS.md` |
| **Pi** | Symlinks `~/.pi/agent/AGENTS.md` |
| **Antigravity** | Symlinks `~/.gemini/config/AGENTS.md` (and `<profile>/config/AGENTS.md` for T3 Code isolated Antigravity profiles) |
| **Amp** | Symlinks `~/.config/amp/AGENTS.md` and `~/.config/AGENTS.md` |
| **Muse** | Symlinks `~/.config/muse/AGENTS.md` |
| **Grok Build** | Symlinks `~/.grok/AGENTS.md` |
| **Copilot CLI** | Symlinks `~/.copilot/copilot-instructions.md` |
| **Kiro** | Symlinks `~/.kiro/steering/AGENTS.md` |
| **Cursor** | No home file (Cursor User Rules live inside its editor settings, not a markdown file). |

> [!NOTE]
> If an agent's home instruction file already exists as a regular file you wrote by hand, `mxtp` leaves it untouched and reports zero-secret metadata to the hub rather than overwriting your work. Both hub-local and remote paired machines' separate instruction files appear under **Instructions → Agents' own files** (with machine pills, 1-click **Merge into Global**, **Import all**, machine-qualified **Leave it outside**, and collapsible CLI staging hints). Paired machines automatically stage clean files as `Kind::Instruction` proposals — or you can run `mxtp instructions propose` on that machine.

### Opting an agent out of Global `AGENTS.md`

On the **Instructions** page (inside the expandable row drawer or on the `Global AGENTS.md` detail page), each installed agent with a home instruction file has an interactive switch (saved to `[instructions] global-off` in `mixtape/placements.toml`):

- Turning an agent **OFF** suppresses any `"Not read by …"` warning for it and, on the next `mxtp run`, removes **only** Mixtape's symlink (or strips **only** Mixtape's `@<store>` import line from `~/.claude/CLAUDE.md`) without touching any content you wrote by hand.
- Cursor has no global markdown file (User Rules live in editor settings), so its switch stays locked with an `(i)` explanation.

## Project instructions

When `projects_dir` is set in `hub.toml`, Mixtape discovers repositories containing agent files and shows each project's `AGENTS.md`, `CLAUDE.md`, `CLAUDE.local.md`, and `GEMINI.md` on the **Instructions** page alongside a compact monospace byte & line size readout (highlighting files approaching or exceeding Codex's `32 KB` default cap so you can spot files to prune).

- Edits to project instruction files commit directly to that repository's `main` branch.
- Saves refuse if the repository is not on `main` or if the file has uncommitted changes outside Mixtape.
- Each installed agent on a project instruction file shows an interactive switch (saved under `[instructions.project.<slug>."<file>"]` in `mixtape/placements.toml`):
  - **Native readers** (for example Claude Code on `CLAUDE.md` or Codex on `AGENTS.md`) show ON and locked with an `(i)` explanation.
  - **Unread agents with a bridge** can be toggled **ON** in one click to have Mixtape maintain a local git-excluded bridge (a relative symlink such as `AGENTS.md → CLAUDE.md` or `AGENTS.md → CLAUDE.local.md`, or a Claude Code `@AGENTS.md` import file marked with `<!-- mixtape-instruction-bridge -->`, excluded via `# mixtape:instruction-bridges:start`..`end` in `.git/info/exclude`). Toggling OFF removes the bridge cleanly and never touches user-authored or git-tracked files.
  - **Ignoring unread warnings**: clicking **Ignore** (or toggling an agent OFF) records it in `off`, silencing `"Not read by …"` without modifying your repository.
  - Mixtape automatically hides its own local bridge files from the **Instructions** list so bridged repositories never show duplicate rows.

## Claude Code's `AGENTS.md` mode

Claude Code supports reading `AGENTS.md` in project repositories via its built-in plugin setting (`instructionFiles` in `~/.claude/settings.json`, Claude Code `>= 2.1.277`). You can manage this global setting across your machines directly from the **Instructions** page (including project views and project `AGENTS.md` / `CLAUDE.md` detail asides) or via the CLI:

```sh
mxtp instructions claude-mode alongside
# Alias:
mxtp instructions claude-reads-agents-md alongside
```

Available modes:

- `when-no-claude-md` (default): loads `AGENTS.md` only when a project has no `CLAUDE.md`.
- `alongside`: always loads `AGENTS.md` as well as `CLAUDE.md`.
- `never`: ignores `AGENTS.md` and loads only `CLAUDE.md`.

## Persistent agent workspaces (`/agents`)

If you connect persistent external agents (such as OpenBot, GrokBot, or Muse) on the **Agents** page (`/agents`), their backed-up instruction and identity files (`INSTRUCTIONS.md`, `SOUL.md`, `IDENTITY.md`, `USER.md`, `AGENTS.md`, `TOOLS.md`) also appear directly in the **Instructions** scope picker under the **Agents** group (`?scope=agent:<slug>`, alongside **Global** and **Projects**).

- Agent scopes are read-only synced backups in Mixtape Hub and Mixtape Desktop's offline view; click **Open workspace** to inspect all backed-up files, sync status, or disconnect the workspace on `/agents/<slug>`.
- See [Agent Workspaces](/agent-workspaces/) for setup and backup details, and [External agent workspaces (`mxtp agents`)](/cli/#external-agent-workspaces-mxtp-agents) for CLI sync and daemon options.

## Editing from the terminal or an agent

```sh
# List all global and project instruction files
mxtp instructions list

# Read global AGENTS.md
mxtp instructions show global

# Replace global AGENTS.md from a file or stdin
mxtp instructions set global --file ./AGENTS.md
cat AGENTS.md | mxtp instructions set global --file -

# Update a project's CLAUDE.md
mxtp instructions set my-project --file ./CLAUDE.md --claude

# Toggle per-agent opt-outs or local git-excluded bridges
mxtp instructions agents global AGENTS.md --off codex
mxtp instructions agents my-project CLAUDE.md --on codex --off copilot
mxtp instructions agents my-project CLAUDE.md --clear codex

# Discover and merge outside agent home instruction files across the hub and paired machines
mxtp instructions outside [--machine laptop] [--json]
mxtp instructions import codex --machine laptop --dry-run
mxtp instructions import --all

# On a paired machine: stage local outside instruction files as proposals for the hub
mxtp instructions propose [--all] [--dry-run] [--json]
```

Agents can also call `list_instructions`, `read_instruction`, `upsert_instruction`, `list_review_items`, and `bring_in` (for clean hub-local outside instruction files and clean non-flagged instruction proposals) on the built-in `mixtape` MCP server.
