# Harnesses see what mxtp wrote

The outcome check behind distribution: after a real Send and a real `mxtp run`, each
installed harness binary is asked, offline, what it actually loaded from the machine's
HOME: skills (and whether each is switched off), instruction files, hooks and subagents.
Not "the links look right" but "Claude Code lists the skill".

## Routes

This feature has no hub routes of its own; it drives Send and the client API.

- `GET /`
- `GET /settings`
- `POST /send/review`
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
  read (and `[instructions] global-off` opt-outs + local project instruction bridges are applied by `mxtp`).
- The `no-rm` hook (pre-tool-use, Bash) is seen where Mixtape writes hooks and the harness can
  show them offline; Claude Code also runs it.
- The `reviewer` subagent is linked/rendered across Claude Code (`~/.claude/agents`), Grok Build (reading `~/.claude/agents` or `~/.grok/agents`), Codex (rendered `~/.codex/agents/reviewer.toml`), and OpenCode (rendered `~/.config/opencode/agents/reviewer.md`); slash commands are placed for Claude Code, Grok Build, Pi (`~/.pi/agent/prompts`), and OpenCode (`~/.config/opencode/commands`).
- A skill switched off for some agents in `mixtape/placements.toml` is gone (or reported off)
  for those agents only, after the next Send and `mxtp run`.
- A project checkout (`~/Projects/shop`, cloned from its remote) gets its own `stock` skill
  in every harness run inside it.
- Offline MCP config probes (`e2e/lib/mcp-probe.mjs`) verify Claude Code plugin MCP, Codex TOML table survival across `codex mcp add` (which historically dropped `# mixtape:` comments, hence `codex-mcp.json` ownership tracking), Pi `mcp.json`, and Antigravity `mcp_config.json`; OpenCode MCP (`~/.config/opencode/opencode.jsonc`, local stdio + `{file:<token>}` HTTP gateway) is written by `mixtape-harness::mcp::opencode` but not yet probed in `e2e/lib/mcp-probe.mjs`; unified gateway mode (`mxtp mcp-proxy`) also wires Codex, Antigravity, and T3 Code.
- **T3 Code isolated Antigravity profiles (T-113)**: `mixtape_fs::harness::t3_antigravity_config_dirs` discovers up to 32 sorted symlink-free `~/.t3/userdata/providers/antigravity/<64-hex>/config/` dirs (marking Antigravity present even on T3-only installs without `~/.gemini/config`). `mxtp` reconciles per-profile `AGENTS.md` (honoring `global-off`, never creating root `<hash>/AGENTS.md`), `hooks.json` (`0600` on creation, preserving user hooks via `Keeper`), and existing `mcp_config.json` (skipping symlinks to `~/.gemini/config/mcp_config.json`, reporting conflicts on foreign symlinks, and leaving absent files untouched for T3 to symlink), guarded by `apply::verify_t3_antigravity_target` so private T3 state (`antigravity-acp/`, `usage-home/`, `t3-runtime-modes.json`, `config/config.json`, `config/projects/`) is never touched. Covered by `crates/mixtape-client/tests/suite/t3_antigravity.rs`.

## How to get to it (user POV)

Auto-sync Update #1 on first sign-in, or **Settings → I Sync & updates** (`/settings#updates`) → **Send update** when sync is paused / an owner-signed build waits. On the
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
- every harness mxtp knows is probed (keeps the probes in step with `mixtape-harness` layouts)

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
| Antigravity | skills (standalone `~/.gemini/config` + T3 isolated `<64-hex>/config` profiles tested in `t3_antigravity.rs`) | `agy acp` JSON-RPC `initialize`, `authenticate` (`gemini-api-key`, dummy key), `session/new`; `available_commands_update` |
| Gemini CLI | skills with `[Disabled]` | `gemini skills list` (`GEMINI_CLI_TRUST_WORKSPACE=true` for a project run) |
| Copilot CLI | skills with `enabled`, `~/.copilot/copilot-instructions.md` | `copilot skill list --json`, `copilot instruction list` |
| Cursor, Kiro | nothing: recorded as a gap | `cursor-agent` has no offline listing; `kiro-cli` lists only after a sign-in |
| Claude Desktop (MCP host) | local stdio servers + `mxtp mcp-stdio` gateway bridges (per-server and unified) in `claude_desktop_config.json` (tracked in `claude-desktop-mcp.json`) | verified by `crates/mixtape-harness/src/mcp/claude_desktop.rs`, `crates/mixtape-client/src/plan/mcp.rs`, and `crates/mixtape-client/src/mcp_proxy.rs` (consumes skills/memory/instructions via MCP rather than harness folders) |
| T3 Code (host) | `mcpServers` in `~/.t3/userdata/settings.json` (`t3-mcp.json`), regular-file themes in `~/.t3/userdata/themes/*.json` (`t3-themes.json`), optional `keybindings.json` | verified by `crates/mixtape-harness/src/mcp/t3.rs`, `crates/mixtape-harness/src/t3.rs`, `crates/mixtape-client/src/plan/t3.rs`, and `crates/mixtape-client/tests/suite/t3.rs` |
| Herdr (host) | host marker `.config/herdr` (no skill/instruction/hook folders); Mixtape Look + themes + GPUI overlay | verified by `crates/mixtape-client/tests/suite/herdr_overlay.rs`, `crates/mixtape-client/tests/suite/themes.rs`, and `herdr-overlay.md` |

## Evidence

- Screenshots: `front page: synced`, `sent`, `machines: laptop up to date`, `placements sent`, and `check before sending: a skill with its own servers`.
- Per probe a text attachment `<harness> · <step>.txt`: the parsed summary and what the
  harness itself printed. Each `mxtp run` output is attached too.
- Side effects: `mxtp run` says `Update <first> is applied` / `Update <first+1> is applied`; Knowledge
  isn't ahead of its remote after Send.

## Gaps

- **Known E2E / probe drift (outside `.agents/skills/verify/`)**: `e2e/lib/mcp-probe.mjs:162` fails `codex-markers` on `codex-cli 0.177.4` because modern `codex mcp add` preserves `# mixtape:probe` inline comments (`commentsKept: true`), which breaks the probe's literal `[mcp_servers.probe]\n` string check; `e2e/journeys/harnesses/harnesses.spec.mjs:136-144,171-177` also carries stale `type: "bug"` annotations claiming `placements.toml` switches and project checkouts aren't built yet.
- Codex (`.codex/agents/*.toml`) and OpenCode (`.config/opencode/agents/*.md`) subagents are rendered by `mxtp` and tested in Rust (`crates/mixtape-client/tests/suite/commands.rs`, `crates/mixtape-harness/tests/suite/commands.rs`), but `e2e/lib/harnesses.mjs` currently still returns `agents: null` for Codex and OpenCode.
- OpenCode MCP (`~/.config/opencode/opencode.jsonc`) is covered by `crates/mixtape-harness/src/mcp/opencode.rs` unit/golden tests rather than `e2e/lib/mcp-probe.mjs`.
- T3 Code isolated Antigravity profiles (`T-113`) are verified in `crates/mixtape-client/tests/suite/t3_antigravity.rs`, not yet in `e2e/journeys/harnesses/harnesses.spec.mjs`.

- Instruction files: OpenCode, Amp, Antigravity and Gemini CLI have no offline way to say
  which they loaded. Codex shows the text, not the path.
- Cursor and Kiro can't be asked offline at all, so what mxtp writes for them is checked
  only by `crates/mixtape-client/tests/suite/run.rs` and the facts in `HARNESSES.md`.
- Gemini CLI's and Copilot CLI's hooks show only in a signed-in session, so the hooks Mixtape
  writes there are checked against the formats, not seen by the agents. Gemini CLI and
  Copilot CLI are usually not installed under mise: put their `node_modules/.bin` on PATH
  to run their probes (`npm install --prefix <dir> @google/gemini-cli @github/copilot`).
- Hooks: Antigravity shows hooks only by running them, and offline only SessionStart runs
  (`no-rm` is pre-tool-use). Mixtape writes no hooks for Muse, though its layout names
  `~/.config/muse/settings.json` (`plan.rs` renders Claude, Grok, Codex, Antigravity,
  Gemini CLI and Copilot CLI). OpenCode, Pi and Amp take hooks as plugins, which Mixtape doesn't write.
- Switches: no known way to switch a skill off in Antigravity, Cursor or Kiro, so it isn't
  checked there.
- Amp (`amp.permissions` reject rules), Muse (`skills.activation` in settings.json) and Grok
  Build (`[skills] disabled` in `~/.grok/config.toml`) have per-skill switches Mixtape doesn't
  use yet (`mixtape_harness::switches` covers Claude Code, Codex, OpenCode, Pi, Gemini CLI
  and Copilot CLI).
- Codex lists Mixtape's hook as `trustStatus: untrusted`; it won't run until the owner trusts
  it in Codex. Grok Build marks it `waitsForFolderTrust`. Neither is driven.
- Hooks running in harnesses other than Claude Code would need a model turn each; only
  Claude Code has a fake model here.

## Gotchas

- `machine().mxtp` in `e2e/lib/world.mjs` is now async (`spawn`); `mxtp(m, …)` in `e2e/lib/harnesses.mjs` additionally sets `USER: "verify"`.
- mise shims re-download under a sandbox HOME; binaries are resolved with the real HOME
  first. OpenCode, Amp, and Gemini CLI are node scripts, so `node` is linked too.
- Worlds live under the real HOME, and harnesses walk up from the cwd: Amp picked up the real
  `~/.claude/skills`, Claude Code the real `~/.claude/CLAUDE.md`, Pi the repo's `AGENTS.md`.
  Home-level probes therefore run in a fresh git folder under `$XDG_RUNTIME_DIR`.
- Pi, Muse, Grok Build, and Gemini CLI load a project's skills only once the folder is trusted. Project
  probes trust it for that run only (`pi --approve`, `muse --trust-workspace`,
  `GROK_FOLDER_TRUST=0`, `GEMINI_CLI_TRUST_WORKSPACE=true`), as the owner would at the trust prompt.
- OpenCode's `/api/skill` shows only built-ins for the first seconds; the probe polls until
  the list stops changing. `opencode debug agents` also needs loopback.
- Without `AMP_API_KEY` Amp starts a sign-in flow and hangs; a dummy key is never used offline.
