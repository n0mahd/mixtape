---
title: Hooks
nav_title: Hooks
description: Define event-driven agent hooks once, carry their executable scripts safely across machines, and keep every front end under the same validation rules.
section: Using Mixtape
order: 4
stripe: hooks
---

Hooks run shell commands or scripts in response to agent lifecycle events — for example, blocking dangerous shell commands before a tool runs, formatting files after an edit, or loading session context on startup.

## Hook layout

Global hooks live in `<knowledge>/hooks/<name>/` (and project hooks in `<project>/.agents/hooks/<name>/`):

```text
hooks/
  block-force-push/
    hook.toml
    run.sh
    guard.py
```

### `hook.toml` format

```toml
event = "pre-tool-use"
description = "Refuse git push --force"
matcher = "Bash"
timeout = 10
harnesses = ["claude-code", "codex", "gemini-cli"]  # optional; omit for all supporting harnesses
machines = ["laptop", "desktop"]                    # optional; restrict to named machines
```

### Supported events

| Mixtape event | Tool matcher allowed? | Claude Code / Codex / Muse / Grok Build / Copilot CLI | Antigravity | Gemini CLI |
|---|---|---|---|---|
| `session-start` | No | `SessionStart` | `session-start` | `SessionStart` |
| `user-prompt` | No | `UserPromptSubmit` | *(skipped)* | `BeforeAgent` |
| `pre-tool-use` | Yes | `PreToolUse` | `pre-tool-use` | `BeforeTool` |
| `post-tool-use` | Yes | `PostToolUse` | `post-tool-use` | `AfterTool` |
| `stop` | No | `Stop` | `stop` | `AfterAgent` |

OpenCode, Pi, and Amp use TypeScript/JavaScript plugins rather than JSON hook entries, and Cursor and Kiro hooks are not yet written by Mixtape. See [Supported Agents & File Paths](/harnesses/#hook-formats) for details and tool-name mapping notes.

> [!IMPORTANT]
> Different harnesses use different tool names and JSON payloads (for example, Antigravity uses `run_command` instead of `Bash` and camelCase protojson payloads). Use `harnesses = [...]` in `hook.toml` to scope a hook to the harnesses its script understands.

## Editing hooks

- **In the hub UI:** open **Hooks** to create, edit, import, or delete Global hooks. Every save validates the manifest, checks the carried script for secrets, ensures the script has a shebang (`#!`) and stays under 64 KiB, sets executable permissions (`0755`), and commits in one git commit.
- **Through the built-in MCP server:** agents can call `list_hooks`, `read_hook`, and `upsert_hook`. The MCP server runs the exact same validation checks as the hub editor.
- **From the CLI:**

```sh
mixtaped hooks list --json
mixtaped hooks show block-force-push
mixtaped hooks import --all
mixtaped hooks remove block-force-push
```

- **Project hooks:** edit `.agents/hooks/<name>/` directly inside the project repository and commit to `main`.

## Carried scripts and safety checks

Mixtape carries a hook's script inside `hooks/<name>/` rather than referencing loose paths on a single machine:

- **Executable bit required:** if a hook script committed by hand is not marked executable (`chmod +x`), `mixtaped` skips it and flags it until fixed.
- **No escaping symlinks:** a hook folder or script that is a symlink (or contains one) is skipped.
- **Secret detection:** importing or saving a hook runs Mixtape's secret detector and refuses scripts containing credential shapes.
- **Machine-only skips:** if a hook references a script that only exists on another machine, or is limited via `machines = [...]`, skipping it on other machines is normal and never shown as a red fault on the Machines page.
- **Non-destructive config writes:** `mixtaped` marks every hook entry it writes (trailing `# mixtape:<name>` in shell commands, or top-level key `mixtape:<name>` in Antigravity) so your hand-edited hooks in the same config file are always preserved.
