---
title: Routines & Scheduled Tasks
nav_title: Routines
description: Back up T3 Code scheduled tasks and browse global and agent routines in your git-backed Hub — read-only, secret-free, and zero-terminal.
section: Using Mixtape
order: 10
stripe: hooks
---

**Routines** backs up recurring scheduled tasks and automated routines — such as **T3 Code** `scheduled_tasks` alongside **OpenBot** workspace routines (`workspaces/<agent>/routines/*.md`) and manual routines — into your git-backed Knowledge repository so prompts, schedules, execution modes, model preferences, and optional gate scripts stay versioned, browsable, and secret-free.

Routines sync is strictly **backup-only**: T3 Code and external agents remain the source of truth for their own runtime databases, Mixtape never patches a harness database, and local hand-edits in git are never silently overwritten.

## Git layout & where routines live in the UI

Mixtape stores routines in two locations under your Knowledge repository, keeping each nested in its owning flow rather than carving out a separate top-level aggregate:

- **Agent workspace routines (`<knowledge>/workspaces/<agent>/routines/*.md`):** Backed-up Markdown routine definitions from connected [Agent Workspaces](/agent-workspaces/) (such as OpenBot, GrokBot, or Muse) live directly inside each agent's detail view under the **Routines** tab (`/agents/<slug>?tab=routines`, alongside Identity, Memory, Skills, MCP, and Files).
- **T3 Code & machine scheduled tasks (`<knowledge>/routines/<slug>/`):** Backed-up T3 Code scheduled tasks (`source = "t3"`) and manual routines (`source = "manual"`). Each folder contains:
  - `routine.toml` (schema v1): title, source, machine, schedule (`interval`, `fixed_time`, `once`, `cron`, `webhook`, `event`), execution modes, workspace strategy, model selection, and boolean flags (`has_gate_script`, `has_webhook_trigger`, `schedule.has_signature`).
  - `PROMPT.md`: the routine's Markdown prompt, scanned by Mixtape's content scanner (`FormatMarkdown`).
  - `gate.sh` *(optional)*: stored strictly **non-executable (`0644`)** as a backup copy only, scanned as code (`FormatCode`), and never executed by Mixtape.

Deterministic slugs for synced T3 tasks take the form `<machine-slug>-<title-slug>-<short-id6>` (clamped to 64 characters) so tasks across multiple machines never collide.

## Opt-in T3 Code backup & zero-terminal Settings toggle

T3 scheduled task backup is **off by default** (`t3_backup = false`) and lives quietly under **Settings → T3 Code tasks** (`/settings#t3-routines`, with no standalone left-rail item). Once enabled (or whenever backed-up tasks exist), **Settings → T3 Code tasks** offers an **Open backed-up tasks →** link to `/routines`, which lists only `routines/<slug>/` tasks (never aggregating agent workspaces):

- **Hub-wide toggle (`<knowledge>/mixtape/routines.toml`):** Controlled via the 1-click toggle in **Settings → T3 Code tasks** (`/settings#t3-routines`) or `GET`/`PATCH /api/admin/routines/settings`:
  ```toml
  schema = 1
  t3_backup = true
  ```
- **Per-machine override (`~/.config/mixtape/client.toml`):** Optional `[routines]` table lets any individual machine opt in or opt out locally regardless of the Hub default:
  ```toml
  [routines]
  # Omit t3_backup to follow Hub-synced mixtape/routines.toml;
  # set true or false to override locally on this machine.
  t3_backup = true
  # Optional overrides:
  # t3_userdata_dir = "~/.t3/userdata"
  # interval_secs = 300
  ```

When enabled, `mxtp daemon` gates routine collection on cheap non-following metadata stamps (`statev2.sqlite` + `statev2.sqlite-wal` size and mtime) so idle machines perform **zero SQLite forks**, and `mxtp run` performs a one-shot backup when T3's database is present.

## What is backed up — and what is never queried or stored

- **Strict closed SQL allowlist:** Local T3 collection opens `~/.t3/userdata/statev2.sqlite` read-only (`PRAGMA query_only = ON`, symlink and `-wal`/`-shm`/`-journal` sidecar refusal) and queries only 18 allowlisted non-secret columns on `scheduled_tasks` plus sanitized project titles from `projection_projects` (never raw filesystem paths).
- **Explicitly excluded:** `webhook_token`, `webhook_secret`, `last_run_error`, `last_run_webhook_delivery_id`, `scheduled_task_webhook_*`, `workflow_hooks`, `task_folders`, `workflow_triggers`, and ephemeral run counters are never queried or sent.
- **Independent secret refusal:** Prompts and gate scripts are scrubbed fail-closed on collection, and the Hub independently runs `secret.FirstLine` during reconciliation (`SkipSecretRefused`), refusing any secret-bearing routine without blocking clean routines in the same snapshot.
- **No silent overwrites or deletions:** Local hand-edits are preserved as `local_drift` or recorded as a three-way `conflict` in `<state_dir>/routines/<source-key>.json` (mode `0600`, out of git). Removing a task in T3 marks `remote_removed = true` in sync state while keeping its git backup intact until you remove it explicitly (`mxtp routines remove <slug>`).

## CLI & MCP reference

- **CLI:** See [Routines & scheduled tasks (`mxtp routines`)](/cli/#routines-scheduled-tasks-mxtp-routines) for `mxtp routines list`, `show`, `sync` (including `--dry-run`), and `remove`.
- **MCP:** Agents on paired machines and read-only `mixtape:read` OAuth apps can inspect routines with [`list_routines`](/mcp-tools/#listroutines) and [`read_routine`](/mcp-tools/#readroutine).
