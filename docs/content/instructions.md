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

Your global instructions live at `<knowledge>/AGENTS.md`. On every paired machine, `mixtaped` connects each installed agent's home instruction path to that single file:

| Agent | How Mixtape connects global `AGENTS.md` |
|---|---|
| **Claude Code** | Adds a single `@<path>` import line inside `~/.claude/CLAUDE.md`, keeping any other lines you wrote yourself. |
| **Codex** | Symlinks `~/.codex/AGENTS.md` |
| **OpenCode** | Symlinks `~/.config/opencode/AGENTS.md` |
| **Pi** | Symlinks `~/.pi/agent/AGENTS.md` |
| **Antigravity** | Symlinks `~/.gemini/config/AGENTS.md` |
| **Amp** | Symlinks `~/.config/amp/AGENTS.md` and `~/.config/AGENTS.md` |
| **Muse** | Symlinks `~/.config/muse/AGENTS.md` |
| **Grok Build** | Symlinks `~/.grok/AGENTS.md` |
| **Gemini CLI** | Symlinks `~/.gemini/GEMINI.md` |
| **Copilot CLI** | Symlinks `~/.copilot/copilot-instructions.md` |
| **Kiro** | Symlinks `~/.kiro/steering/AGENTS.md` |
| **Cursor** | No home file (Cursor User Rules live inside its editor settings, not a markdown file). |

> [!NOTE]
> If an agent's home instruction file already exists as a regular file you wrote by hand, `mixtaped` leaves it untouched and reports it rather than overwriting your work. You can import its contents into Mixtape and then remove or move the local file aside.

## Project instructions

When `projects_dir` is set in `hub.toml`, Mixtape discovers repositories containing agent files and shows each project's `AGENTS.md` and `CLAUDE.md` on the **Instructions** page.

- Edits to project instruction files commit directly to that repository's `main` branch.
- Saves refuse if the repository is not on `main` or if the file has uncommitted changes outside Mixtape.

## Claude Code's `AGENTS.md` mode

Claude Code supports reading `AGENTS.md` in project repositories via its built-in plugin setting (`instructionFiles` in `~/.claude/settings.json`). You can manage this setting across your machines from the hub's **Instructions** page or via the CLI:

```sh
mixtaped instructions claude-mode claude-md-or-agents-md
```

Available modes:

- `claude-md-or-agents-md` (default): loads `AGENTS.md` when a project has no `CLAUDE.md`.
- `claude-md-and-agents-md`: loads both `CLAUDE.md` and `AGENTS.md`.
- `claude-md`: ignores `AGENTS.md` and loads only `CLAUDE.md`.
- `managed-only`: drops project instruction files.

## Editing from the terminal or an agent

```sh
# List all global and project instruction files
mixtaped instructions list

# Read global AGENTS.md
mixtaped instructions show global

# Replace global AGENTS.md from a file or stdin
mixtaped instructions set global --file ./AGENTS.md
cat AGENTS.md | mixtaped instructions set global --file -

# Update a project's CLAUDE.md
mixtaped instructions set my-project --file ./CLAUDE.md --claude
```

Agents can also call `list_instructions`, `read_instruction`, and `upsert_instruction` on the built-in `mixtape` MCP server.
