# Routines & Scheduled Tasks

Recurring scheduled task and routine backup & inspection for Mixtape (`<knowledge>/routines/<slug>/` alongside agent workspace routines under `<knowledge>/workspaces/<agent>/routines/*.md`) — storing `routine.toml`, `PROMPT.md`, and strictly non-executable (`0644`) `gate.sh` backups in Knowledge git with out-of-git three-way sync baselines under `<stateDir>/routines/<source-key>.json`, opt-in Hub-wide toggle (`<knowledge>/mixtape/routines.toml`, `t3_backup = false` default), WAL-gated read-only T3 Code `statev2.sqlite` collection, `mxtp routines` CLI parity, and read-only Core MCP tools (`mixtape:read` safe).

## Routes
- `GET /agents` (embeds `#routines` section; accepts `?source=` / `?scope=` filters)
- `GET /routines` (`303 See Other` redirect to `/agents#routines`, preserving `?source=`, `?scope=`, and `?t3_backup=`)
- `POST /routines/settings` (redirects back to `/agents#routines` by default or validated relative `back`)
- `GET /routines/{slug}` (`Section: "/agents"`, `BackHref: "/agents#routines"`)
- `POST /routines/{slug}/remove` (redirects back to `/agents?routine_removed=<slug>#routines`)
- Desktop offline `localui`: `GET /agents` (embedded `#routines` section), `GET /routines` (`303 See Other` to `/<base>/agents#routines`), `GET /routines/{slug}` (read-only local-first routes in `desktop/internal/localui/` and `desktop/internal/policy/`)
- `POST /api/routines/sync`
- `GET /api/admin/routines/settings`
- `PATCH /api/admin/routines/settings`
- `GET /api/admin/routines`
- `GET /api/admin/routines/{slug}`
- `DELETE /api/admin/routines/{slug}`

## Sub-features
- **Hub Web UI (`/agents#routines`, `/routines/{slug}`) & Offline Desktop `localui`**:
  - Routines lives as a first-class **Routines** section (`#routines`) directly inside **Agents** (`/agents`), with no standalone `Routines` left-rail item; the left rail highlights **Agents** on `/agents` and `/routines/{slug}`, and the top-bar `Routines (N)` button jumps straight to `#routines`.
  - Zero-terminal 1-click **Automatic T3 Code task backup** toggle inside `#routines` (`POST /routines/settings` with `back=/agents#routines`, owner passkey + masked CSRF) toggling `<knowledge>/mixtape/routines.toml` `t3_backup` (`true`/`false`), with `mxtp routines sync` and `[routines]` `client.toml` tucked inside a collapsible **Advanced / CLI** disclosure.
  - Unified list of Global / Machine routines (`routines/<slug>/`) and Agent workspace routines (`workspaces/<agent-slug>/routines/*.md`) with Scope/Source filter pills (`All`, `T3 Code`, `OpenBot`, plus `agent:<slug>` when present) staying on `/agents` (`?source=...#routines` / `?scope=...#routines`), human-readable schedules (`Every 30m`, `Mon/Wed/Fri at 09:00`, `One-time`, `Webhook trigger`), Enabled/Paused pills, scanner risk chips, Sync badges (`Synced`, `Drift`, `Conflict`, `Removed`, `Error`), calm webhook-secret exclusion note, and properly URL-escaped `/agents/<agent-slug>?file=routines/<slug>.md` links.
  - Detail page (`GET /routines/{slug}`) showing `BackHref: /agents#routines`, **Agents** highlighted in the left rail, the full metadata grid (Source, Machine, Project, Schedule, Enabled, Execution mode, Workspace strategy, Model, Sync state / drift notice), sanitized Markdown `PROMPT.md`, collapsible read-only `gate.sh` viewer labeled **Non-executable backup (`0644`)** with scanner flags highlighted, defense-in-depth secret refusal/withholding (never reflecting raw secrets in HTML), and owner-only **Remove backup** (`POST /routines/{slug}/remove`, preserving git history and pruning `RoutineStates`).
  - Mixtape Desktop offline `localui` renders the embedded `#routines` section on `GET /agents` (redirecting `GET /routines` to `/<base>/agents#routines`) and serves read-only `GET /routines/{slug}` directly from synced local Knowledge (replacing owner write controls with a calm offline read-only banner / Hub setting badge), watches `<knowledge>/routines/` in `computeLocalFingerprint` via symlink-safe `hashShallowDir`, and matches `IsLocalFirstPath` 1:1 in `desktop/internal/policy/policy.go` and `desktop/internal/policy/bridge.js`.
- **Routine config & git layout**: `<knowledge>/routines/<slug>/routine.toml` (schema v1: `source`, `machine`, `external_id`, `title`, `enabled`, `project`, `has_gate_script`, `has_webhook_trigger`, `[schedule]`, `[execution]`, `[workspace_strategy]`, `[model]`), `PROMPT.md` (scanned as `FormatMarkdown`), and optional `gate.sh` (stored strictly non-executable `0644`, scanned as `FormatCode`, never executed by Mixtape). Deterministic T3 slugs follow `<machine-slug>-<title-slug>-<short-id6>` clamped to 64 chars.
- **Hub-wide toggle & per-machine override**: `<knowledge>/mixtape/routines.toml` (`schema = 1`, `t3_backup = false` default) managed via `GET`/`PATCH /api/admin/routines/settings` with symlink refusal; paired machines can override locally via `[routines]` (`t3_backup`, `t3_userdata_dir`, `interval_secs`) in `~/.config/mixtape/client.toml`.
- **Backup-only paired machine sync (`POST /api/routines/sync`)**: Authenticated via paired machine bearer token, bounded at 4 MiB JSON body, enforces strict machine identity binding (`snapshot.Machine == client.Machine` and per-routine `Config.Machine`), serialized per `<source>-<machine-slug>` lock, runs deterministic three-way reconciliation (`internal/core/routines/reconcile.go`) with independent Hub-side `SkipSecretRefused` enforcement, never overwrites local hand-edits (`local_drift` / `conflict`), never deletes local backups on remote removal (`remote_removed = true` in state only), commits atomically with `Mixtape-Change: routine-sync`, `Mixtape-Source: <source>`, and `Mixtape-Machine: <machine>` trailers, writes `gate.sh` as `0644` with symlink refusal, and persists `<stateDir>/routines/<source-key>.json` (`0600`).
- **Read-only T3 Code collector (`internal/routines/t3_collector.go`)**: Opens `~/.t3/userdata/statev2.sqlite` read-only (`PRAGMA query_only = ON`, strict symlink/non-regular refusal on `statev2.sqlite` and `-wal`/`-shm`/`-journal` sidecars) with a closed 18-column allowlist on `scheduled_tasks` plus sanitized project titles from `projection_projects` (never raw filesystem paths, never `webhook_token`, `webhook_secret`, `last_run_error`, or webhook delivery tables). Daemon polling (`mxtp daemon`) gates SQLite collection on non-following metadata stamps (`statev2.sqlite` + `-wal` size/mtime) for zero idle SQLite forks.
- **Admin JSON & CLI parity (`mxtp routines`)**:
  - `mxtp routines list [--scope all|global|agent:<slug>] [--source all|t3|openbot|manual] [--json]` → `GET /api/admin/routines`
  - `mxtp routines show <slug> [--agent <agent-slug>] [--json]` → `GET /api/admin/routines/{slug}`
  - `mxtp routines remove <slug> [--json]` → `DELETE /api/admin/routines/{slug}`
  - `mxtp routines sync [--t3-dir <dir>] [--sqlite3 <bin>] [--dry-run] [--json]` (local paired-machine T3 collector → `POST /api/routines/sync`, plus WAL-gated daemon loop and one-shot `mxtp run` sync when enabled).
- **Read-only Core MCP tools (`/gateway/mixtape`, `/mcp`)**:
  - `list_routines` (optional `scope`, `source` filters) — returns unified global + agent workspace routines, scanner flags, sync summaries, and current `mixtape/routines.toml` settings.
  - `read_routine` (`slug`, optional `agent`) — returns global routine config, `PROMPT.md`, non-executable `0644` `gate.sh` notice + content, and sync state, or an agent workspace routine's Markdown content; withholds any secret-bearing config, prompt, gate script, or agent routine (`secret detected`).
  - Both tools are safe under OAuth 2.1 `mixtape:read` scope.

## How to get to it (user POV)
- Hub Web UI & Mixtape Desktop: open **Agents** in the left rail and scroll to the **Routines** section (or click the top-bar **Routines** pill to jump to `#routines`) to toggle automatic T3 Code task backups in 1 click, filter Global/Machine and Agent routines, inspect `PROMPT.md` and read-only `gate.sh` (`0644`) backups, or remove a backup while preserving git history. Visiting `/routines` redirects cleanly to `/agents#routines`.
- Terminal (CLI token after `mxtp login <hub-url>`): `mxtp routines list|show|remove`, or `GET`/`PATCH /api/admin/routines/settings` to toggle Hub-wide `t3_backup`.
- Paired machine (opt-in local backup): `mxtp routines sync [--dry-run] [--t3-dir <dir>]`, or enable `t3_backup = true` in Hub settings / `[routines]` in `~/.config/mixtape/client.toml` for `mxtp daemon` and `mxtp run`.
- Built-in Core MCP (`/gateway/mixtape`, `/mcp`): `list_routines` and `read_routine`.

## Driving it with control-mixtape

Preconditions:
- Isolated world launched (`control-mixtape launch --run-id routines-check`) and `control-mixtape doctor --run-id routines-check` passed.

- **Toggle settings, sync, inspect, and remove a T3 routine**:
  1. Verify default `t3_backup = false` and enable it via `GET`/`PATCH /api/admin/routines/settings`, confirming `<knowledge>/mixtape/routines.toml` is committed in git.
  2. Run a paired-machine sync against a seeded temporary T3 userdata dir: `control-mixtape mxtp --run-id routines-check routines sync --t3-dir <tmp-t3-dir> --json` (and `--dry-run` first) and verify git log contains `Mixtape-Change: routine-sync`, `gate.sh` has mode `0644`, zero secret bytes landed in git, and `<stateDir>/routines/t3-<machine>.json` exists with mode `0600`.
  3. Read back via CLI (`control-mixtape hub-cli --run-id routines-check routines list --json`, `routines show <slug> --json`) and Core MCP (`list_routines`, `read_routine`).
  4. Remove via CLI (`control-mixtape hub-cli --run-id routines-check routines remove <slug> --json`) and verify `<knowledge>/routines/<slug>/` is deleted while git history is preserved and `<stateDir>/routines/t3-<machine>.json` is pruned.

## Journeys
- `internal/core/routines/routines_test.go` — Pure `routine.toml` parser/formatter, deterministic slug derivation, schedule/config validation, secret refusal, and three-way reconciliation matrix (`backup` mode, `local_drift`, `conflict`, `remote_removed`, `SkipSecretRefused`).
- `internal/routines/t3_collector_test.go` — Read-only T3 `statev2.sqlite` collector, closed 18-column allowlist, project title sanitization, multiline secret redaction, `-wal`/`-shm`/`-journal` symlink/non-regular refusal, and partial-inventory safety.
- `internal/routines/state_store_test.go` — Atomic `0600` `<stateDir>/routines/<source-key>.json` persistence and symlink refusal.
- `internal/hubapi/routines_test.go` — Auth/machine-spoof/4 MiB body cap, backup commits + `0644` `gate.sh` + `SkipSecretRefused`, settings `GET`/`PATCH` + symlink refusal, unified global + agent routine list/show, secret withholding (`400 Bad Request` via admin API & `isError` via MCP), concurrent sync + delete `-race` safety (including mismatched/malformed `routine.toml`), and OAuth 2.1 `mixtape:read` Core MCP verification.
- `internal/web/routines_handlers_test.go` — Hub `/routines` empty state, 1-click `POST /routines/settings` toggle + CSRF + git commit, unified list & Scope/Source filters, human-readable schedules, Sync badges (`Synced`/`Drift`/`Conflict`/`Removed`/`Error`), detail metadata grid, sanitized `PROMPT.md`, non-executable `0644` `gate.sh` viewer + scanner flags, defense-in-depth secret withholding, symlink refusal, `POST /routines/{slug}/remove` + `RoutineStates` pruning, and strict CSP hygiene.
- `desktop/internal/localui/localui_test.go`, `desktop/internal/policy/policy_test.go`, `desktop/cmd/mixtape-desktop-ui/local_routing_test.go` — Offline Desktop `localui` `/routines` & `/routines/{slug}` rendering, fingerprint invalidation on `<knowledge>/routines/`, `IsLocalFirstPath` Go/JS 1:1 parity, secret withholding, and symlink refusal.
- `internal/client/routines_test.go` — `client.toml` `[routines]` parsing/round-trip, `mxtp routines list|show|sync|remove` CLI, WAL-gated daemon stamp gating (zero idle SQLite forks), and one-shot `mxtp run` sync.

## Gaps
- Two-way push synchronization from Mixtape back to T3 Code (intentionally backup-only).

## Gotchas
- `POST /api/routines/sync` strictly binds `snapshot.Machine` (and every routine's `Config.Machine`) to the authenticated paired machine's name, returning `403 Forbidden` on mismatch.
- `gate.sh` is always written and backed up as non-executable `0644`; Mixtape never executes backed-up gate scripts.
- `DELETE /api/admin/routines/{slug}` prunes the deleted slug from every matching `<stateDir>/routines/<source-key>.json` under that source's lock (re-loading fresh when `routine.toml` was hand-edited, malformed, or pointed at a different machine) so concurrent `POST /api/routines/sync` never races on state files.
