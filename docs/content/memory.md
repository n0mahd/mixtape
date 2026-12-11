---
title: Memory & Proposals
nav_title: Memory
description: Store git-backed memory notes in your knowledge repo and bring notes written on other machines back through reviewed proposals.
section: Using Mixtape
order: 3
stripe: memory
---

Memory holds durable context your agents should remember across sessions and machines: personal preferences, project architecture notes, operational procedures, and feedback from past corrections.

## Store memory in your knowledge repo

Shared memory notes live as plain markdown files under `<knowledge>/memory/` (for example `memory/deploy-notes.md` or nested paths like `memory/hosts/laptop/disk.md`). Notes can include optional YAML frontmatter (`type`: `user`, `feedback`, `project`, or `reference`, and `host`: `all` or a machine name) so the hub and agents can filter them cleanly.

Every edit made through the hub UI, CLI (`mxtp memory set`), or the built-in `mixtape` MCP server (`upsert_memory`) is committed directly to git.

```sh
# List memory notes
mxtp memory list --json

# Read a note
mxtp memory show deploy-notes

# Write or update a note from a file or stdin
mxtp memory set deploy-notes --file ./deploy-notes.md

# Delete a note (refuses git-ignored files so nothing is lost)
mxtp memory remove deploy-notes

# Discover and import outside notes across the hub and paired machines (including Global stray notes)
mxtp memory outside [--machine laptop] [--json]
mxtp memory import --all --dry-run
mxtp memory import --all

# On a paired machine: list or stage local Claude Code notes (project or stray) as proposals
mxtp memory propose [--all] [--dry-run] [--json]
```

## Outside memory & cross-machine return (Proposals)

Agents like Claude Code write per-project memory notes locally on whichever machine you happen to be using (including repositories Mixtape does not track yet). Because paired machines never push directly to your hub's git repository without review, `mxtp` reports zero-secret outside memory metadata and sends notes that Mixtape does not yet have back to the hub as **Proposals**:

1. On the hub (**Memory → Outside Mixtape**), registered project notes, unregistered Global stray notes (imported as `memory/<slug>.md`), and remote paired machines' outside notes appear with calm machine pills, 1-click **Import**, **Import all**, and machine-qualified **Leave it outside** controls.
2. On any paired machine, `mxtp` scans local Claude Code memory notes automatically (or on demand via `mxtp memory propose`), refusing symlinks and secret-holding notes.
3. Proposals are sent to the hub (`POST /api/proposals`) — or queued in `~/.local/state/mixtape-client/outbox/` (mode `0600`) when offline and flushed on the next run.
4. On the hub, pending proposals are held outside git in `<state_dir>/proposals.json` and appear on **Home → To review** and under **Memory → From your machines** (never as red machine faults on the Machines page).
5. Each proposal shows which machine and login sent it, rendered safely as escaped text with scanner flags highlighted and hub-computed diffs.
6. **Import** (or `mxtp memory import` / `mxtp proposals approve <id>`) commits the note to your knowledge repo; **Decline** (`mxtp proposals decline <id>`) deletes the staged proposal. Agents calling `bring_in` can fold in clean non-replacing notes and stray notes, while scanner-flagged or replacing proposals always require owner review.

> [!NOTE]
> If a machine has its own local checkout of your knowledge repo, you can set `memory_store = "~/Knowledge"` in `~/.config/mixtape/client.toml` (or pass `--memory-store ~/Knowledge` to `mxtp pair`) so Claude Code's per-repo memory folders link directly into that checkout.

## Managing proposals from the CLI

```sh
mxtp proposals list --json
mxtp proposals approve <id>
mxtp proposals decline <id>
```

## Memory Dreaming

Memory Dreaming keeps your shared memory store compact, accurate, and contradiction-free by periodically consolidating recent agent sessions, pending proposals, and outside notes.

### Enabling and scheduling on the hub

Open **Memory** on the hub and turn on **Dreaming** (requires a verified passkey session; turning it off is 1-click). Mixtape stores the policy in `mixtape/dream.toml` in your knowledge repo and syncs it to paired machines in signed updates.

- **Cadences:**
  - **Weekly or every N sessions** (default: 15 sessions) — runs whenever 7 days have passed *or* at least N new agent sessions occurred since the last dream.
  - **Daily** — every 24 hours.
  - **Weekly** — every 7 days.
  - **Every N sessions** — triggers by local session count (`1`–`500`), counting both top-level and subagent transcripts across Claude Code, Codex, Pi, Antigravity CLI, and Antigravity / T3 using file timestamps only (never reading transcript contents).
  - **Manual only** — disables automatic background runs while keeping the `dream` policy saved for manual `mxtp dream run` passes.
- **Light vs. Deep passes:** Routine runs execute a **Light** pass (last 7–14 days of agent transcripts, pending proposals, and outside notes). Every 30 days by default (`deep_interval_days`, configurable `1`–`365`), Mixtape automatically recommends a **Deep** pass that audits the full store across global (`memory/*.md`), host (`memory/hosts/<host>/*.md`), and project (`memory/projects/<project>/*.md`) tiers.
- **Machine & agent assignment:** Pick one paired machine and one allowlisted headless CLI agent (`claude-code`, `codex`, `opencode`, `antigravity`, `gemini`, or `pi`). After a normal `mxtp` sync pass succeeds on that machine, `mxtp` checks whether a pass is due and spawns a detached background pass protected by an exclusive lock (`dream.lock`) and a 60-minute failure backoff (`dream-last-attempt`). Summaries are secret-masked and posted to `POST /api/dream/report`. Headless runs fail closed (preserving backoff without advancing the last-dream timestamp) if an agent exits `0` without producing a summary or hits a headless permission denial.
- **Antigravity headless permissions:** When running `antigravity` (`agy`), `mxtp` passes a session-only `--settings` JSON allowlist granting only the read-only `mixtape` MCP tools plus `upsert_memory` and `bring_in` (never `mcp(mixtape/*)` or skill/instruction/secret write tools), preserving any existing `permissions` rules from `~/.gemini/antigravity-cli/settings.json` without modifying it on disk.

### Built-in `dream` skill (and overriding it)

Every paired machine automatically receives the read-only built-in `dream` skill at `~/.local/share/mixtape/builtin-skills/dream/SKILL.md` (`0444`) alongside the built-in `mixtape` skill, so any agent can run a memory consolidation pass on demand even before automatic background dreaming is turned on in **Memory → Dreaming**.

If you keep your own `skills/dream/SKILL.md` in your knowledge repo, **your skill always wins** and the built-in copy is not installed; you can also toggle `dream` per agent in `mixtape/placements.toml`. Automatic background dreaming still stays off until you explicitly enable it in **Memory → Dreaming** (`mixtape/dream.toml`).

### Running Dreaming from the CLI

```sh
# Inspect policy, local session count since last dream, due state, and last run
mxtp dream status

# Run one pass now (auto-picks Light vs. Deep from deep_interval_days)
mxtp dream run

# Force Light or Deep mode, override the agent, or preview without running
mxtp dream run --light
mxtp dream run --deep --agent codex
mxtp dream run --dry-run
```
