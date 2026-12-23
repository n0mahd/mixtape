# Harnesses see what mxtp wrote

The outcome check behind distribution: after a real Send and a real `mxtp run`, each
installed harness binary is asked, offline, what it actually loaded from the machine's
HOME: skills (and whether each is switched off), instruction files, hooks and subagents.
Not "the links look right" but "Claude Code lists the skill".

## Routes

This feature has no hub routes of its own; it drives Send and the client API.

- `GET /`
- `GET /settings`
- `GET /send/review/{id}`
- `POST /send/start`
- `POST /send/finish`
- `GET /machines`
- `POST /api/pair`
- `GET /api/release`
- `POST /api/report`

## Sub-features

- Global skills from Knowledge and public skills (deploy, pdf-tools, review) are listed by
  every harness mxtp treats as present.
- The global `AGENTS.md` is loaded, where the harness can say which instruction files it
  read. (Note: `planInstructions` and `planProjectCheckouts` in `internal/client/plan.go` do not yet apply `[instructions] global-off` or local project instruction bridges.)
- The `no-rm` hook (pre-tool-use, Bash) is seen where Mixtape writes hooks and the harness can
  show them offline; Claude Code also runs it. **Custom (code-backed) hooks (T-145a/b)** (`mode = "custom"`, `events = [...]`) inject `MIXTAPE_HOOK_EVENT=<event-id>` across every hook-capable harness with matcher gated strictly to tool events (`internal/harness/hooks.go`, `internal/client/desired.go`, `internal/client/custom_hooks_test.go`), and Antigravity hooks also sync to T3 Code isolated Antigravity profiles (`.t3/userdata/providers/antigravity/<64-hex>/config/hooks.json`).
- The `reviewer` subagent is linked/rendered across Claude Code (`~/.claude/agents`), Grok Build (reading `~/.claude/agents` or `~/.grok/agents`), Codex (rendered `~/.codex/agents/reviewer.toml`), and OpenCode (rendered `~/.config/opencode/agents/reviewer.md`); slash commands are placed for Claude Code, Grok Build, Pi (`~/.pi/agent/prompts`), and OpenCode (`~/.config/opencode/commands`).
- A skill switched off for some agents in `mixtape/placements.toml` is gone (or reported off)
  for those agents only, after the next Send and `mxtp run`.
- A project checkout (`~/Projects/shop`, cloned from its remote) gets its own `stock` skill
  in every harness run inside it.
- Offline MCP config probes (`e2e/lib/mcp-probe.mjs`) verify Claude Code plugin MCP, Codex TOML `# mixtape:` markers (surviving `codex mcp add`), Pi `mcp.json`, and Antigravity `mcp_config.json`; unified gateway mode (`mxtp mcp-proxy`) also wires Codex, Antigravity, and T3 Code, while Claude Desktop uses `mxtp mcp-stdio` in both per-server and unified modes.
- **Retired harness**: Gemini CLI (`"gemini"` / `"gemini-cli"`) is retired (`internal/core/kernel/harness.go`); Antigravity owns `.gemini/config`.

## How to get to it (user POV)

Auto-sync Update #1 on first sign-in, or **Settings → Sync & updates** (`/settings#updates`) → **Send update** when sync is paused / an owner-signed build waits. On the
machine: `mxtp pair <hub> <code> --machine laptop`, then `mxtp run`. Machines shows the
laptop "Update N, up to date" with a row per agent harness (`T3 Code`, `Herdr`, and
`Claude Desktop` are hosts/MCP-only consumers rather than harness rows). Per-agent switches
toggle directly in the Hub UI (`placements.md`) and commit `mixtape/placements.toml`.

## Journeys

`e2e/journeys/harnesses/harnesses.spec.mjs` (desktop only: probes don't depend on the
viewport; phone skips with that reason). Probes are in `e2e/lib/harnesses.mjs`
(`probe(name, { home, cwd, marker, check, trust })`, `probeAll`).

- the owner sends and a laptop with every harness applies it
- every harness lists the global skills
- instructions, hooks and subagents are seen where each harness reports them
- Claude Code runs the `no-rm` hook cleanly
- a skill switched off for some agents is gone for them only
- a project checkout's own skill shows inside it
- every harness mxtp knows is probed (keeps the probes in step with `internal/harness/layout.go` layouts)

`e2e/journeys/harnesses/skill-plugin.spec.mjs`: a server written as
`${HOME}/Knowledge/bin/server.js` is skipped by mxtp, and Claude Code (offline, throwaway
HOME) lists only Mixtape's other server, with nothing run from Knowledge. Also there: a skill carrying its own servers is shown
before sending and not installed (the check page says why, mxtp skips it, and Claude Code's
`/context` on the machine lists no server or plugin from it).

`e2e/lib/mcp-probe.mjs`: standalone offline real-binary MCP config probe (`node e2e/lib/mcp-probe.mjs`) across Claude Code, Codex, Pi, and Antigravity.

## Per harness

Every probe runs the real binary (resolved with `mise which` under the real HOME, linked
into `target/verify/<run>/harness-bin`) with the machine's sandbox env, no API keys, a hard
timeout, and under `unshare -rn` (no network) except Claude Code. Home-level probes run in a
fresh git folder outside the repo and the real HOME.

| Harness | Proven | Probe |
|---|---|---|
| Claude Code | skills, subagent `reviewer`, `~/.claude/CLAUDE.md` and the imported store `AGENTS.md`, the PreToolUse:Bash hook firing | `claude -p /context --output-format stream-json --verbose` with `ANTHROPIC_BASE_URL=http://127.0.0.1:9` (init line `skills`, `agents`; `memory_files`); then `claude -p … --include-hook-events` against a fake Messages API on loopback that asks for one Bash call (`hook_started`/`hook_response` `PreToolUse:Bash`) |
| Codex | skills with `enabled`, the `no-rm` hook (`# mixtape:no-rm`), the instructions' text | `codex app-server` JSON-RPC `initialize`, `skills/list`, `hooks/list`; `codex debug prompt-input` holds the global AGENTS.md line |
| OpenCode | skills; switch via the build agent's `skill` deny rules | one shell in the namespace: `opencode serve` + `opencode api … /api/skill` polled until it settles, then `opencode debug agents` |
| Pi | skills, `~/.pi/agent/AGENTS.md` and the text in the prompt | `pi --mode rpc --offline --no-session -e <probe extension>`: `get_commands` (`skill:<name>`), then `/mixtape-probe` writes `contextFiles` |
| Amp | skills; switch via `amp permissions test skill` | `amp skill list --json`, `amp permissions test skill --json --name <skill>` (dummy `AMP_API_KEY`) |
| Muse | skills with `activation`, `~/.config/muse/AGENTS.md` | `muse skills list --json`; `muse exec --provider echo --json hi` then the session's `session.jsonl` `<rules-file …>` |
| Grok Build | skills with `disabled`, `.grok/AGENTS.md` (and `.claude/CLAUDE.md`), the `no-rm` hook via Claude's settings, subagent `reviewer` | `grok inspect --json` |
| Antigravity | skills | `agy acp` JSON-RPC `initialize`, `authenticate` (`gemini-api-key`, dummy key), `session/new`; `available_commands_update` |
| Copilot CLI | skills with `enabled`, `~/.copilot/copilot-instructions.md` | `copilot skill list --json`, `copilot instruction list` |
| Cursor, Kiro | nothing: recorded as a gap | `cursor-agent` has no offline listing; `kiro-cli` lists only after a sign-in |
| Claude Desktop (MCP host) | wired via `mxtp mcp-stdio` in `claude_desktop_config.json` (tracked in `claude-desktop-mcp.json`) | verified by `internal/harness/` and `internal/client/mcp_proxy.go` (consumes skills/memory/instructions via MCP rather than harness folders) |
| Herdr (host) | GPUI `mods/mixtape-overlay/` mod + Mixtape Look (`mxtp themes apply herdr-desktop`, `mxtp herdr-overlay`) | verified by `internal/overlay/themes_herdr_test.go`, `internal/overlay/overlay_test.go`, and `herdr-app check`/`shot` (`herdr-overlay.md`) |
| T3 Code (host) | `mcpServers` in `~/.t3/userdata/settings.json` (`t3-mcp.json`), regular-file themes in `~/.t3/userdata/themes/*.json` (managed via `planT3Themes`; `mxtp themes` tracks `t3-themes.json`), optional `keybindings.json`, and T3 isolated Antigravity profile hooks | verified by `internal/harness/`, `internal/client/e2e_sync_test.go`, `internal/overlay/themes.go`, and `internal/overlay/overlay_test.go` |

## Evidence

- Screenshots: `front page: synced`, `sent`, `machines: laptop up to date`, `placements sent`, and `check before sending: a skill with its own servers`.
- Per probe a text attachment `<harness> · <step>.txt`: the parsed summary and what the
  harness itself printed. Each `mxtp run` output is attached too.
- Side effects: `mxtp run` says `Update <first> is applied` / `Update <first+1> is applied`; Knowledge
  isn't ahead of its remote after Send.

## Gaps

- Codex (`.codex/agents/*.toml`) and OpenCode (`.config/opencode/agents/*.md`) subagents are rendered by `mxtp` and tested in Go (`internal/harness/commands_test.go`), but `e2e/lib/harnesses.mjs` currently still returns `agents: null` for Codex and OpenCode.
- Custom (code-backed) multi-event hooks (`T-145a/b`, `MIXTAPE_HOOK_EVENT`) are tested in Go (`internal/harness/hooks_test.go`, `internal/client/custom_hooks_test.go`) and not yet probed in `harnesses.spec.mjs`.

- Instruction files: OpenCode, Amp and Antigravity have no offline way to say
  which they loaded. Codex shows the text, not the path.
- Cursor and Kiro can't be asked offline at all, so what mxtp writes for them is checked
  only by `internal/client/e2e_sync_test.go` and the facts in `HARNESSES.md`.
- Copilot CLI's hooks show only in a signed-in session, so the hooks Mixtape
  writes there are checked against the formats, not seen by the agent. Copilot CLI is
  usually not installed under mise: put its `node_modules/.bin` on PATH
  to run its probe (`npm install --prefix <dir> @github/copilot`).
- Hooks: Antigravity shows hooks only by running them, and offline only SessionStart runs
  (`no-rm` is pre-tool-use). Mixtape writes no hooks for Muse, though its layout names
  `~/.config/muse/settings.json` (`internal/client/plan.go` renders Claude, Grok, Codex, Antigravity
  and Copilot CLI). OpenCode, Pi and Amp take hooks as plugins, which Mixtape doesn't write.
- Switches: no known way to switch a skill off in Antigravity, Cursor or Kiro, so it isn't
  checked there.
- Amp (`amp.permissions` reject rules), Muse (`skills.activation` in settings.json) and Grok
  Build (`[skills] disabled` in `~/.grok/config.toml`) have per-skill switches Mixtape doesn't
  use yet (`internal/harness/switches.go` covers Claude Code, Codex, OpenCode, Pi
  and Copilot CLI).
- Codex lists Mixtape's hook as `trustStatus: untrusted`; it won't run until the owner trusts
  it in Codex. Grok Build marks it `waitsForFolderTrust`. Neither is driven.
- Hooks running in harnesses other than Claude Code would need a model turn each; only
  Claude Code has a fake model here.

## Gotchas

- `machine().mxtp` is synchronous and blocks the in-process proxy, so `mxtp pair` fails
  with "error sending request"; use `mxtp(m, …)` from `e2e/lib/harnesses.mjs`.
- mise shims re-download under a sandbox HOME; binaries are resolved with the real HOME
  first. OpenCode and Amp are node scripts, so `node` is linked too.
- Worlds live under the real HOME, and harnesses walk up from the cwd: Amp picked up the real
  `~/.claude/skills`, Claude Code the real `~/.claude/CLAUDE.md`, Pi the repo's `AGENTS.md`.
  Home-level probes therefore run in a fresh git folder under `$XDG_RUNTIME_DIR`.
- Pi, Muse and Grok Build load a project's skills only once the folder is trusted. Project
  probes trust it for that run only (`pi --approve`, `muse --trust-workspace`,
  `GROK_FOLDER_TRUST=0`), as the owner would at the trust prompt.
- OpenCode's `/api/skill` shows only built-ins for the first seconds; the probe polls until
  the list stops changing. `opencode debug agents` also needs loopback.
- Without `AMP_API_KEY` Amp starts a sign-in flow and hangs; a dummy key is never used offline.
