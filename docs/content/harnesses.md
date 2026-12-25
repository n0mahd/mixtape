---
title: Supported Agents & File Paths
nav_title: Supported agents
description: Exact home paths, skill folders, instruction files, hook formats, skill switches, MCP configs, and subagent/command support for every harness.
section: Reference
order: 2
---

Mixtape never patches an agent binary. It only writes each agent's own documented config files, and only the specific entries Mixtape manages — leaving your own files and hand edits intact.

All paths below are relative to `$HOME`.

## Overview by agent

| Agent | Skills | Global instructions | Hooks | MCP servers | Per-skill off switch |
|---|---|---|---|---|---|
| **Claude Code** | `.claude/skills` | `.claude/CLAUDE.md` (`@` import) | `.claude/settings.json` (`hooks`) | Local + Gateway (plugin in `.claude/skills/mixtape-mcp`) | `.claude/settings.json` / repo `.claude/settings.local.json` |
| **Claude Desktop** | *(via MCP prompts & `mixtape://skills/*`)* | *(via MCP `initialize` & `mixtape://instructions/global`)* | *(none)* | Local + Gateway via `mxtp mcp-stdio` (`claude_desktop_config.json`) | *(none)* |
| **Codex** | `.agents/skills`, `.codex/skills` | `.codex/AGENTS.md` | `.codex/hooks.json` | Local (`.codex/config.toml`) | `.codex/config.toml` (`[[skills.config]]`) |
| **OpenCode** | `.config/opencode/skills`, `.claude/skills`, `.agents/skills` | `.config/opencode/AGENTS.md` | *(JS/TS plugins)* | Local + Gateway (`.config/opencode/opencode.jsonc`) | `.config/opencode/opencode.jsonc` (`permission.skill`) |
| **Pi** | `.pi/agent/skills`, `.agents/skills` | `.pi/agent/AGENTS.md` | *(TS extensions)* | Local + Gateway (`.pi/agent/mcp.json`) | `.pi/agent/settings.json` (`skills`) |
| **Antigravity** | `.gemini/config/skills`, `.gemini/antigravity-cli/skills` | `.gemini/config/AGENTS.md` *(+ T3 isolated profiles)* | `.gemini/config/hooks.json` *(+ T3 isolated profiles)* | Local + Unified proxy (`.gemini/config/mcp_config.json`) | *(none)* |
| **Amp** | `.config/agents/skills`, `.agents/skills`, `.config/amp/skills`, `.claude/skills` | `.config/amp/AGENTS.md`, `.config/AGENTS.md` | *(TS plugins)* | *(planned)* | *(none)* |
| **Muse** | `.config/muse/skills`, `.agents/skills`, `.claude/skills`, `.codex/skills` | `.config/muse/AGENTS.md` | `.config/muse/settings.json` | *(planned)* | *(none)* |
| **Grok Build** | `.grok/skills`, `.agents/skills`, `.claude/skills`, `.cursor/skills` | `.grok/AGENTS.md` | `.grok/hooks/mixtape.json` | *(planned)* | *(none)* |
| **Cursor** | `.cursor/skills`, `.claude/skills`, `.codex/skills`, `.grok/skills`, `.agents/skills` | *(editor User Rules)* | *(reads Claude Code's)* | *(planned)* | *(none)* |
| **Copilot CLI** | `.copilot/skills`, `.agents/skills` | `.copilot/copilot-instructions.md` | `.copilot/hooks/mixtape.json` | *(planned)* | `.copilot/settings.json` (`disabledSkills`) |
| **Kiro** | `.kiro/skills` | `.kiro/steering/AGENTS.md` | *(not written yet)* | *(planned)* | *(none)* |
| **T3 Code** | *(host — runs the agents above)* | — | — | Local + Unified proxy (`.t3/userdata/settings.json`) | *(none)* |
| **Herdr** | *(host — runs the agents above)* | — | — | — | — |

T3 Code and Herdr are agent hosts: Mixtape detects them and displays them on the Machines page, and they automatically pick up the files Mixtape writes for the underlying agents they launch. For **T3 Code**, Mixtape also syncs `mcpServers` in `.t3/userdata/settings.json`, installs the built-in dual-mode **Mixtape** (`mixtape.json`) theme into `.t3/userdata/themes/`, optionally syncs `<knowledge>/t3/themes/<slug>.json` and `<knowledge>/t3/keybindings.json`, and reconciles `config/hooks.json`, `config/AGENTS.md`, and any existing regular `config/mcp_config.json` inside T3 Code's isolated Antigravity profiles (`.t3/userdata/providers/antigravity/<64-hex>/config/`) — without ever touching machine-local T3 state (`providerInstances`, auth/tokens, `state.sqlite`, `attachments/`, `worktrees/`, `deviceHosts`, `antigravity-acp/`, `usage-home/`, `t3-runtime-modes.json`, `config/config.json`, or root `<hash>/AGENTS.md`).

## Hook formats

Mixtape writes hook entries without overwriting your hand-authored hooks by marking every managed entry:

- **Claude Code, Codex, Muse:** adds a trailing shell comment `# mixtape:<name>` to each managed command.
- **Grok Build:** writes `.grok/hooks/mixtape.json` holding only hooks not already delivered through Claude Code's settings.
- **Copilot CLI:** writes `.copilot/hooks/mixtape.json` with `# mixtape:<name>` markers.
- **Antigravity:** writes under top-level key `mixtape:<name>` in `.gemini/config/hooks.json` and, when T3 Code isolated Antigravity profiles exist, in each `.t3/userdata/providers/antigravity/<64-hex>/config/hooks.json` (mode `0600` on creation, skipping symlinks already pointing to `~/.gemini/config/hooks.json`).

> [!NOTE]
> Codex requires hooks outside managed config to be trusted once in Codex's own `config.toml` trust state when a hook changes.

## Slash commands and subagents

Stored once in Claude Code's markdown format under `<knowledge>/commands/<name>.md` and `<knowledge>/agents/<name>.md`:

| Agent | Slash commands | Subagents |
|---|---|---|
| **Claude Code** | Linked into `.claude/commands/<name>.md` | Linked into `.claude/agents/<name>.md` |
| **Grok Build** | Linked into `.grok/commands/` (or shared `.claude/commands/`) | Linked into `.grok/agents/` (or shared `.claude/agents/`) |
| **Pi** | Linked into `.pi/agent/prompts/<name>.md` | *(none)* |
| **Codex** | *(none; Codex uses skills)* | Rendered as `.codex/agents/<name>.toml` (`name`, `description`, `developer_instructions`) |
| **OpenCode** | Linked/rendered into `.config/opencode/commands/` | Rendered as `.config/opencode/agents/<name>.md` (`description`, `mode: subagent`) |

When rendering a subagent for Codex or OpenCode, Mixtape omits `model` (each harness names models differently) and skips rendering subagents that specify a `tools` restriction rather than silently dropping the restriction.

## MCP server formats

- **Claude Code:** managed plugin folder `.claude/skills/mixtape-mcp` (`plugin.json` + `.mcp.json`). Gateway servers use `headersHelper` reading `~/.local/state/mixtape-client/gateway/headers.json`. Mixtape never writes `~/.claude.json`.
- **Claude Desktop:** `mcpServers` in `~/Library/Application Support/Claude/claude_desktop_config.json` (macOS) or `~/.config/Claude/claude_desktop_config.json` (Linux) with zero foreign top-level keys, tracked via `~/.local/state/mixtape-client/claude-desktop-mcp.json`. Built-in `mixtape` and gateway servers bridge over local stdio via `mxtp mcp-stdio [--server <name>]` with zero secrets written to `claude_desktop_config.json`, while preserving all user-owned servers and preferences untouched.
- **Codex:** `[mcp_servers.<name>]` in `.codex/config.toml` marked with `# mixtape:<name>` and tracked in `~/.local/state/mixtape-client/codex-mcp.json` (so Codex rewriting its own file never orphans Mixtape entries).
- **OpenCode:** `.config/opencode/opencode.jsonc` entries marked `// mixtape:<name>`. Gateway servers reference `{file:<gateway>/token}`.
- **Pi:** `.pi/agent/mcp.json` with managed names listed under `"mixtape:mcpServers"`. Gateway servers reference `!cat '<gateway>/auth'`.
- **Antigravity:** `.gemini/config/mcp_config.json` with managed names listed under `"mixtape:mcpServers"`.
- **T3 Code:** `mcpServers` in `.t3/userdata/settings.json` using T3 Code's `{ enabled, transport }` schema with zero foreign top-level keys, tracked via `~/.local/state/mixtape-client/t3-mcp.json`. Preserves all unrelated T3 settings untouched.

## T3 Code themes and keybindings

When `~/.t3` exists on a paired machine, `mxtp` automatically installs the built-in dual-mode **Mixtape** (`mixtape.json`) theme into `~/.t3/userdata/themes/` (dark default with flat light variant and Tactile Studio CSS; automatically removes unmodified legacy `mixtape-light.json` / `mixtape-dark.json` files while never overwriting a user-customized `mixtape.json`). You can also add optional shared files to your knowledge repo:

- **`t3/themes/<slug>.json`** — synced into `~/.t3/userdata/themes/<slug>.json` (lowercase slug filenames; defining `t3/themes/mixtape.json` overrides the built-in theme).
- **`t3/keybindings.json`** — synced into `~/.t3/userdata/keybindings.json` when present as a valid JSON array of binding objects. When absent from your knowledge repo, Mixtape never touches your machine's local `keybindings.json`.

## T3 Code Mixtape overlay (`mxtp t3-overlay`)

To manage Mixtape directly inside T3 Code without forking T3 Code, turn on the loopback overlay proxy in one command (or with one click from **This machine** in **Mixtape Desktop**, where a **T3 Code overlay** card appears automatically whenever T3 Code is installed):

```sh
mxtp t3-overlay enable --configure-t3-desktop   # enable in client.toml, start background service, and configure T3 Code Desktop
mxtp t3-overlay status                          # check detection, service, URL, fingerprint, and Desktop state (--json supported)
mxtp t3-overlay disable                         # stop & remove background service, disable in client.toml, and clean up T3 Code Desktop
```

`mxtp t3-overlay enable` writes `[t3] overlay = true` in `~/.config/mixtape/client.toml` (leaving every other section and comment intact), generates and persists the **ML-DSA-44** signing key at `~/.local/state/mixtape-client/t3-overlay-key.bin` (mode `0600`), and installs & starts a user-level background service (`~/.config/systemd/user/mxtp-t3-overlay.service` on Linux, `~/Library/LaunchAgents/dev.mxtp.t3-overlay.plist` on macOS; when `mxtp` self-updates, any active overlay service is automatically restarted onto the new build). Passing `--configure-t3-desktop` saves a one-time backup to `~/.t3/userdata/desktop-settings.json.mixtape-backup` and atomically writes only `"customFrontend"` in `~/.t3/userdata/desktop-settings.json` (especially helpful on Linux Wayland/Hyprland where Electron hides the native menu bar); reload T3 Code to see the docked Mixtape button (spinning cassette reel or stacked stripes, switchable with live previews from the drawer header's **⚙** settings popover) and slide-over drawer. `mxtp t3-overlay disable` removes `"customFrontend"` only when it points to Mixtape's loopback overlay URL, leaving any third-party custom frontend and all other T3 Code settings untouched.

Inside the drawer you can import skills directly from public GitHub repositories (**+ Add skill → Import from GitHub**) or write new skills, enable/disable skills globally or per agent, restrict Global skills to specific registered projects, filter memory notes by kind, open 1-click MCP secret or OAuth2 sign-in links, inspect conditional **Subagents** and **Artifacts** tabs whenever those features are enabled on your hub (including promoting private artifact previews), review and 1-click **Bring in** hub review items alongside local machine notices from the **Attention** banner or status chip, and open Mixtape Desktop (or fall back to the hub in your browser) from **Open Hub ↗**. Clicking the top-left Mixtape cassette Home icon button opens Mixtape's unified Work Board (`/__mixtape__/board?embed=1`) directly inside T3 Code with full Quote & Cite support, live updates, and automatic refresh whenever `mxtp` updates and restarts the overlay service — proxying your Mixtape Hub's live Work Board over a read-only, cookie-less same-origin loopback bridge whenever the hub is reachable (so Hub board updates appear automatically and remote-machine cards link cleanly to Mixtape Hub) and falling back seamlessly to this machine's local Work Board offline.

You can also run the proxy manually in the foreground and trust it from T3 Code's menu:

```sh
mxtp t3-overlay                  # listens on http://127.0.0.1:47391 (override with --port or --frontend-dir)
```

Then open **View → Use Custom Frontend…** in T3 Code, paste `http://127.0.0.1:47391`, compare the printed **ML-DSA-44** fingerprint, and choose **Trust and Use**. The proxy discovers T3 Code's live stock UI origin from `~/.t3/userdata/server-runtime.json`, mounts an isolated closed Shadow-DOM pill and drawer for Skills, Instructions, Memory, Hooks, and MCP servers, and can also auto-start inside `mxtp daemon` when `[t3] overlay = true` is set in `~/.config/mixtape/client.toml`.

To layer Mixtape's overlay on top of a custom static T3 frontend build (such as a local `apps/web/dist`) while keeping live API, attachment, and WebSocket traffic proxied to T3 Code's server, pass `--frontend-dir <dir>` to `mxtp t3-overlay enable` or `mxtp t3-overlay serve` (stored as `[t3].overlay_frontend_dir` in `~/.config/mixtape/client.toml`; pass `--frontend-dir=""` to return to T3 Code's stock UI).

## Herdr Desktop Mixtape overlay (`mxtp herdr-overlay`)

Herdr Desktop runs native GPUI mods rather than an Electron custom frontend. Enable the standalone **Mixtape** mod in one click from **This machine** in **Mixtape Desktop** (when Herdr Desktop is detected) or from the terminal:

```sh
mxtp herdr-overlay enable     # install mods/mixtape-overlay/ and start the shared local overlay service
mxtp herdr-overlay status     # check Herdr detection, mod, session file, service, and Mixtape Look panel (--json supported)
mxtp herdr-overlay disable    # remove mods/mixtape-overlay/ and stop the shared service if T3 overlay is off
```

`mxtp herdr-overlay enable` installs `~/.config/herdr-app/mods/mixtape-overlay/` (`mod.json`, `main.js`, shared `overlay-core.js`, `mark.svg`) without touching `~/.config/herdr-app/keys.json` (preserving future Herdr default shortcuts) or `~/.t3/userdata/desktop-settings.json`. It reuses the same local loopback overlay service (`mxtp-t3-overlay.service` on Linux, `dev.mxtp.t3-overlay.plist` on macOS) via the private `0600` `~/.local/state/mixtape-client/run/overlay-session.json` file; disabling either T3 Code overlay or Herdr Desktop overlay keeps the shared service running while the other remains enabled.

- **Every Herdr layout**: open Mixtape from Herdr's Command Palette (**Mixtape**) or run `herdr-app do mod.open --name mixtape-overlay`.
- **Mixtape Look**: when Mixtape's Tactile Studio Look (`mxtp themes apply herdr-desktop`) is also installed, Mixtape appears directly as the third right-drawer tab (**Files | Changes | Mixtape**).

## Agent-specific notes

- **Antigravity & T3 isolated profiles:** Mixtape treats `~/.gemini/config` (or valid T3 Code isolated profiles under `~/.t3/userdata/providers/antigravity/<64-hex>/config/`) as Antigravity's marker, and keeps hooks, global `AGENTS.md`, and any non-symlinked `mcp_config.json` synced across standalone and T3-isolated Antigravity profiles without touching OAuth tokens, DBs, logs, or root `<hash>/AGENTS.md`.
- **Cursor Sync Skills:** Mixtape links into `~/.cursor/skills` only when no other installed agent's shared folder already reaches Cursor, avoiding conflicts with Cursor's own skill sync.
