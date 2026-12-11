# Harnesses see what mxtp wrote

The outcome check behind distribution: after a real Send and a real `mxtp run`, each
installed harness binary is asked, offline, what it actually loaded from the machine's
HOME: skills (and whether each is switched off), instruction files, hooks and subagents.
Not "the links look right" but "Claude Code lists the skill".

## Routes

This feature has no hub routes of its own; it drives Send and the client API.

- `GET /`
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
  read.
- The `no-rm` hook (pre-tool-use, Bash) is seen where Mixtape writes hooks and the harness can
  show them offline; Claude Code also runs it.
- The `reviewer` subagent is listed by Claude Code, and by Grok Build, which reads
  `~/.claude/agents`.
- A skill switched off for some agents in `mixtape/placements.toml` is gone (or reported off)
  for those agents only, after the next Send and `mxtp run`.
- A project checkout (`~/Projects/shop`, cloned from its remote) gets its own `stock` skill
  in every harness run inside it.

## How to get to it (user POV)

Home → **To Review** → **Send** (or automatic background sync once signed in). On the
machine: `mxtp pair <hub> <code> --machine laptop`, then `mxtp run`. Machines shows the
laptop "Update 1, up to date" with a row per agent harness (`T3 Code`, `Herdr`, and
`ClaudeDesktop` are hosts/MCP-only consumers rather than harness rows). Per-agent switches
toggle directly in the Hub UI (`placements.md`) and commit `mixtape/placements.toml`.

## Journeys

`e2e/journeys/harnesses/harnesses.spec.mjs` (desktop only: probes don't depend on the
viewport; phone skips with that reason). Probes are in `e2e/lib/harnesses.mjs`
(`probe(name, { home, cwd, marker, check, trust })`, `probeAll`).

- the owner sends and a laptop with every harness applies it
- every harness lists the global skills
- instructions, hooks and subagents are seen where each harness reports them
- Claude Code runs the `no-rm` hook cleanly
- a skill switched off for some agents in `mixtape/placements.toml` is gone for them only
- a project checkout's own skill (`stock`) shows inside it across harnesses
- every harness mxtp knows is probed (keeps the probes in step with `mixtape-harness` layouts)

`e2e/journeys/harnesses/skill-plugin.spec.mjs`: a server written as
`${HOME}/Knowledge/bin/server.js` is skipped by mxtp, and Claude Code (offline, throwaway
HOME) lists only Mixtape's other server, with nothing run from Knowledge. Also there: a skill carrying its own servers is shown
before sending and not installed (the check page says why, mxtp skips it, and Claude Code's
`/context` on the machine lists no server or plugin from it).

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
| Gemini CLI | skills with `[Disabled]` | `gemini skills list` (`GEMINI_CLI_TRUST_WORKSPACE=true` for a project run) |
| Copilot CLI | skills with `enabled`, `~/.copilot/copilot-instructions.md` | `copilot skill list --json`, `copilot instruction list` |
| Cursor, Kiro | nothing: recorded as a gap | `cursor-agent` has no offline listing; `kiro-cli` lists only after a sign-in |
| Claude Desktop (MCP host) | wired via `mxtp mcp-stdio` in `claude_desktop_config.json` (tracked in `claude-desktop-mcp.json`) | verified by `crates/mixtape-harness/src/mcp/` and `crates/mixtape-client/src/mcp_proxy.rs` (consumes skills/memory/instructions via MCP rather than harness folders) |

## Evidence

- Screenshots: front page before Send, after Send, Machines with the laptop up to date, the
  placements change waiting, and sent.
- Per probe a text attachment `<harness> · <step>.txt`: the parsed summary and what the
  harness itself printed. Each `mxtp run` output is attached too.
- Side effects: `mxtp run` says `Update 1 is applied` / `Update 2 is applied`; Knowledge
  isn't ahead of its remote after Send.

## Gaps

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
