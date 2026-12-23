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

Hooks support two modes: **Standard** (default, one static event) and **Custom (code)** (one script whose code handles dynamic logic across any 1 to 5 lifecycle events — tool events are optional).

**Standard mode** (default):

```toml
event = "pre-tool-use"
description = "Refuse git push --force"
matcher = "Bash"
timeout = 10
harnesses = ["claude-code", "codex", "antigravity"]  # optional; omit for all supporting harnesses
machines = ["laptop", "desktop"]                    # optional; restrict to named machines
enabled = false                                     # optional; defaults to true when omitted (pauses hook without deleting it)
```

**Custom (code) mode:**

```toml
description = "Handle dynamic session logic in code"
mode = "custom"
events = ["session-start", "user-prompt", "stop"]   # 1 to 5 unique events; tool events are optional
run = "run.sh"
timeout = 10
```

- When `mode = "custom"` is set, use `events = [...]` instead of `event`.
- Mixtape sets `MIXTAPE_HOOK_EVENT` to the canonical event ID (`session-start`, `user-prompt`, `pre-tool-use`, `post-tool-use`, or `stop`) before running your script across every supporting harness, so a single script can branch with `case "${MIXTAPE_HOOK_EVENT:-}" in ... esac`.
- A silent exit (`exit 0` with no output) adds zero token overhead.
- `matcher` is optional and only applies when `pre-tool-use` or `post-tool-use` is included in `events` (Mixtape attaches the matcher strictly to tool events and omits it on `session-start`, `user-prompt`, and `stop`).

### Supported events

| Mixtape event | Tool matcher allowed? | Claude Code / Codex / Muse / Grok Build / Copilot CLI | Antigravity |
|---|---|---|---|
| `session-start` | No | `SessionStart` | `SessionStart` |
| `user-prompt` | No | `UserPromptSubmit` | `PreInvocation` |
| `pre-tool-use` | Yes | `PreToolUse` | `PreToolUse` |
| `post-tool-use` | Yes | `PostToolUse` | `PostToolUse` |
| `stop` | No | `Stop` | `Stop` |

OpenCode, Pi, and Amp use TypeScript/JavaScript plugins rather than JSON hook entries, and Cursor and Kiro hooks are not yet written by Mixtape. See [Supported Agents & File Paths](/harnesses/#hook-formats) for details and tool-name mapping notes.

> [!IMPORTANT]
> Different harnesses use different tool names and JSON payloads (for example, Antigravity uses `run_command` instead of `Bash` and camelCase protojson payloads). Antigravity's `PreInvocation` also fires before each model invocation in a turn (`invocationNum` is `0` on the first model call of a turn and `1..N` after tool calls), so scripts should gate turn-level reminders on `invocationNum == 0`. Use `harnesses = [...]` in `hook.toml` to scope a hook to the harnesses its script understands.

## Editing and pausing hooks

- **In the hub UI:** open **Hooks** to create, edit, import, pause/enable, or delete hooks. On **New hook** (`/hooks/new`), choose **Standard** (one event) or **Custom (code)** (pick any 1–5 events, optional tool matcher, and starter `MIXTAPE_HOOK_EVENT` shell script), or expand **Import from JSON or command** to paste a hook snippet from Claude Code, Codex, Copilot CLI, Antigravity (including top-level event keys such as `pre_run_command`), or a raw shell command / `#!` script — Mixtape parses it, runs its secret detector and content scanner, fills every form field for review (with a 1-click **Load into form** picker when a paste contains multiple hooks), and commits only when you click **Create**. Custom hooks wear a subtle **Custom** badge on `/hooks`, pending proposals, and offline Mixtape Desktop. Every hook row has an **On / Off** toggle switch to pause a hook without deleting it: pausing sets `enabled = false` in `hook.toml` (omitted when enabled), shows a **Paused** badge on the row, and causes `mxtp` to remove the hook from each harness's config while leaving the hook folder and script intact in git. Every save validates the manifest, checks the carried script for secrets, ensures the script has a shebang (`#!`) and stays under 64 KiB, sets executable permissions (`0755`), and commits in one git commit.
- **Through the built-in MCP server:** agents can call `list_hooks` and `read_hook` (both include `mode`, `enabled`, and `event` or `events`), can stage a new Global hook (Standard or Custom) or a proposed edit to an existing Global hook via `propose_hook`, and when calling `bring_in` on hub-local outside hooks (`hook:*`) or hook script repairs (`hook-script:*`), Mixtape stages them as non-executable hook proposals for owner passkey review rather than committing live executable hooks directly.

## Staged hook proposals (`propose_hook`)

Because hooks execute shell scripts on every paired machine, AI agents can never commit live hooks directly (there is no `upsert_hook` MCP tool). Instead, an agent calls `propose_hook` to stage a new Global hook or an edit to an existing Global hook:

- **Non-executable staging outside git:** proposals are stored in `<state_dir>/proposals.json` (mode `0600`), never committed to git, never written to `hooks/<name>/`, never marked executable on disk, and never synced until you explicitly approve them.
- **Validation and scanning:** Mixtape validates the hook slug, event, matcher, timeout, allowlisted harnesses, script shebang (`#!`, `<= 64 KiB`), carried helper paths, and hard-refuses secrets at submission time. Any content-scanner warnings are surfaced directly on the review card (and cannot be dismissed by agents).
- **Owner review UI with passkey confirmation:** pending proposals appear in **Home → To review**, **Hooks → Pending hook proposals** (`/hooks#hook-proposals`), and `/proposals`, showing full metadata, provenance, full script and carried file contents, a unified diff against the live hook when proposing an edit, and any scanner warnings. You have three one-click actions:
  - **Approve & Enable** *(passkey-confirmed)*: commits `hook.toml` active, `run.sh` (`0755`), and carried files in one git commit and triggers background sync.
  - **Approve Paused** *(passkey-confirmed)*: commits `hook.toml` with `enabled = false` and `run.sh` (`0755`) so the hook stays paused until you enable it on **Hooks**.
  - **Reject**: declines the proposal and wipes its staged files without touching git.
- **No self-approval or CLI bypass:** neither agents (`bring_in`) nor CLI tokens (`mxtp proposals approve`) can approve a hook proposal — approval always requires your passkey confirmation in the hub browser or Mixtape Desktop. Calling `bring_in` on a hub-local `hook:*` or `hook-script:*` item follows the same gate, staging a non-executable `Kind::Hook` proposal (`status: "pending_owner_review"`) at `/hooks#hook-proposals` instead of committing live hooks directly.
- **Outside Mixtape (local & remote):** `/hooks#outside` lists outside hooks discovered on the hub machine alongside outside hooks reported by other paired machines. User scripts in `~/.local/bin/*` are recognized as owner hooks; hooks installed by external tools (for example under `~/.local/share/<tool>/`) wear a calm neutral `Added by <tool>` pill rather than a red error flag and stay out of automatic return and bulk **Import all**, while still letting you import a copy explicitly from the UI or with `--allow-tool`. On remote machine rows, signed-in owners see **Review proposal** when a matching pending proposal with carried script is already waiting, or direct passkey-confirmed **Import** (with inline **Name** and **Only on `<machine>`** checked by default) and **Leave it outside**; signed-out visitors see **Sign in to import**. Commands that were shortened (`…`) or redacted (`[redacted]`) stay disabled for direct Hub import and point to `mxtp hooks propose` on that machine or **New hook**.
- **From the CLI:**

```sh
mxtp hooks list --json
mxtp hooks show block-force-push
mxtp hooks disable block-force-push [--project P]
mxtp hooks enable block-force-push [--project P]
mxtp hooks import [key | --all] [--allow-tool] [--json]
mxtp hooks propose [key | --all] [--allow-tool] [--dry-run] [--json]
mxtp hooks remove block-force-push
```

- **Project hooks:** edit `.agents/hooks/<name>/` directly inside the project repository and commit to `main`.

## Carried scripts and safety checks

Mixtape carries a hook's script inside `hooks/<name>/` rather than referencing loose paths on a single machine:

- **Executable bit required:** if a hook script committed by hand is not marked executable (`chmod +x`), `mxtp` skips it and flags it until fixed.
- **No escaping symlinks:** a hook folder or script that is a symlink (or contains one) is skipped.
- **Secret detection:** importing or saving a hook runs Mixtape's secret detector and refuses scripts containing credential shapes.
- **Machine-only skips:** if a hook references a script that only exists on another machine, or is limited via `machines = [...]`, skipping it on other machines is normal and never shown as a red fault on the Machines page.
- **Non-destructive config writes:** `mxtp` marks every hook entry it writes (trailing `# mixtape:<name>` in shell commands, or top-level key `mixtape:<name>` in Antigravity's `~/.gemini/config/hooks.json` and any T3 Code isolated Antigravity profile `~/.t3/userdata/providers/antigravity/<64-hex>/config/hooks.json`) so your hand-edited hooks in the same config file are always preserved.
