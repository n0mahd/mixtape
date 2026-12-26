# Routines & Scheduled Tasks

Recurring scheduled task and routine backup & inspection for Mixtape (`<knowledge>/routines/<slug>/` alongside agent workspace routines under `<knowledge>/workspaces/<agent>/routines/*.md`) — storing `routine.toml`, `PROMPT.md`, and strictly non-executable (`0644`) `gate.sh` backups in Knowledge git with out-of-git three-way sync baselines under `<stateDir>/routines/<source-key>.json`, opt-in Hub-wide toggle (`<knowledge>/mixtape/routines.toml`, `t3_backup = false` default), WAL-gated read-only T3 Code `statev2.sqlite` collection, `mxtp routines` CLI parity, and read-only Core MCP tools (`mixtape:read` safe).

## Routes
- `GET /agents/{slug}?tab=routines` (agent workspace routines nested cleanly inside each agent's detail view alongside Identity, Memory, Skills, MCP, and Files; `/agents` itself has zero Routines card or button)
- `GET /settings#t3-routines` (quiet opt-in **T3 Code tasks** toggle; shows `Open backed-up tasks →` link to `/routines` only when `t3_backup` is enabled or backed-up tasks exist)
- `GET /routines` (renders `routines.html` directly for `routines/<slug>/` T3 Code & machine scheduled tasks only — no agent workspace aggregation; `Section: "/settings"`, `IsDetail: true`, `BackHref: "/settings#t3-routines"`)
- `GET /routines/settings` (405 `Allow: POST`)
- `POST /routines/settings` (redirects back to `/settings#t3-routines` by default or validated relative `back` such as `/routines`)
- `GET /routines/{slug}` (`Section: "/settings"`, `IsDetail: true`, `BackHref: "/routines"`)
- `GET /routines/{slug}/remove` (405 `Allow: POST`)
- `POST /routines/{slug}/remove` (redirects back to `/routines?removed=<slug>` or validated relative `back`)
- Desktop offline `localui`: `GET /agents/{slug}?tab=routines`, `GET/HEAD /routines`, `GET/HEAD /routines/{slug}` (read-only local-first routes in `desktop/internal/localui/` and `desktop/internal/policy/`)
- `POST /api/routines/sync`
- `GET /api/admin/routines/settings`
- `PATCH /api/admin/routines/settings`
- `GET /api/admin/routines`
- `GET /api/admin/routines/{slug}`
- `DELETE /api/admin/routines/{slug}`

## Sub-features
- **Hub Web UI (`/agents/{slug}?tab=routines`, `/settings#t3-routines`, `/routines`, `/routines/{slug}`) & Offline Desktop `localui`**:
  - Zero standalone `Routines` left-rail item and zero carved-out Routines card/button on `/agents`.
  - Persistent agent workspace routines (`workspaces/<agent-slug>/routines/*.md`) live strictly nested inside each agent's own detail view (`/agents/{slug}?tab=routines`, alongside Identity, Memory, Skills, MCP, and Files); clicking any routine opens its preview inline at `/agents/{slug}?file=routines/...`, with zero jump-out aggregate links in the deck or empty state.
  - Zero-terminal 1-click **T3 Code tasks** toggle lives quietly under **Settings** (`/settings#t3-routines`, matching Cookies/Artifacts; `POST /routines/settings` with `back=/settings#t3-routines`, owner passkey + masked CSRF) toggling `<knowledge>/mixtape/routines.toml` `t3_backup` (`true`/`false`), showing `Open backed-up tasks →` (`/routines`) only when enabled or when backed-up tasks exist.
  - `GET /routines` renders `routines.html` directly (`Section: "/settings"`, `BackHref: "/settings#t3-routines"`) scoped strictly to `routines/<slug>/` T3 Code & machine scheduled tasks (never aggregating agent workspaces), including its own `#t3-backup-settings` **Automatic T3 Code task backup** toggle card (`POST /routines/settings` with `back=/routines`), top-bar `Sign in to manage` / `Manage on Hub` action, `mxtp routines sync` / `[routines]` `client.toml` tucked inside **Advanced / CLI**, source filter pills (`All`, `T3 Code`, optional `Manual`) when multiple sources exist, human-readable schedules (`Every 30m`, `Mon/Wed/Fri at 09:00`, `One-time`, `Webhook trigger`), Enabled/Paused pills, scanner risk chips, Sync badges (`Synced`, `Drift`, `Conflict`, `Removed`, `Error`), and calm webhook-secret exclusion note.
  - Detail page (`GET /routines/{slug}`) showing `BackHref: /routines`, **Settings** highlighted in the rail footer, the full metadata grid (Source, Machine, Project, Schedule, Enabled, Execution mode, Workspace strategy, Model, Sync state / drift notice), sanitized Markdown `PROMPT.md`, collapsible read-only `gate.sh` viewer labeled **Non-executable backup (`0644`)** with scanner flags highlighted, defense-in-depth secret refusal/withholding (never reflecting raw secrets in HTML), and owner-only single inline **Remove backup** (`_confirm_remove.html`, `POST /routines/{slug}/remove`, preserving git history and pruning `RoutineStates`).
  - Mixtape Desktop offline `localui` keeps `/agents` clean (agent routines inside `/agents/{slug}?tab=routines`) and renders read-only `GET/HEAD /routines` and `GET/HEAD /routines/{slug}` directly from synced local Knowledge (showing `Local offline view (read-only)` and `Synced` / `Backed up in git` since `localui` does not hold hub `RoutineStates`), watches `<knowledge>/routines/` and `<knowledge>/mixtape/` in `computeLocalFingerprint` via symlink-safe `hashShallowDir`, and matches `IsLocalFirstPath` 1:1 in `desktop/internal/policy/policy.go` and `desktop/internal/policy/bridge.js`.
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
- Persistent agent routines: open **Agents** in the left rail, click an agent, and open its **Routines** tab (`/agents/{slug}?tab=routines`).
- T3 Code scheduled tasks: open **Settings** in the rail footer, scroll to **T3 Code tasks** (`/settings#t3-routines`), flip **Back up T3 tasks** on, and follow **Open backed-up tasks →** (`/routines`) to inspect `PROMPT.md` and read-only `gate.sh` (`0644`) backups or remove a backup while preserving git history.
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
- `internal/store/routines_test.go` — Knowledge loader (`<knowledge>/routines/<slug>/`), symlink refusal, and `0644` `gate.sh` handling.
- `internal/hubapi/routines_test.go` — Auth/machine-spoof/4 MiB body cap, backup commits + `0644` `gate.sh` + `SkipSecretRefused`, settings `GET`/`PATCH` + symlink refusal, unified global + agent routine list/show, secret withholding (`400 Bad Request` via admin API & `isError` via MCP), concurrent sync + delete `-race` safety (including mismatched/malformed `routine.toml`), and OAuth 2.1 `mixtape:read` Core MCP verification.
- `internal/web/routines_handlers_test.go` — Hub `/routines` empty state, 1-click `POST /routines/settings` toggle + CSRF + git commit, `routines/<slug>/` list & Source filters (`All` / `T3 Code` / `Manual`), human-readable schedules, Sync badges (`Synced`/`Drift`/`Conflict`/`Removed`/`Error`), detail metadata grid, sanitized `PROMPT.md`, non-executable `0644` `gate.sh` viewer + scanner flags, defense-in-depth secret withholding, symlink refusal, `POST /routines/{slug}/remove` + `RoutineStates` pruning, and strict CSP hygiene.
- `desktop/internal/localui/localui_test.go`, `desktop/internal/policy/policy_test.go`, `desktop/cmd/mixtape-desktop-ui/local_routing_test.go` — Offline Desktop `localui` `/routines` & `/routines/{slug}` rendering, fingerprint invalidation on `<knowledge>/routines/`, `IsLocalFirstPath` Go/JS 1:1 parity, secret withholding, and symlink refusal.
- `internal/client/routines_test.go` — `client.toml` `[routines]` parsing/round-trip, `mxtp routines list|show|sync|remove` CLI, WAL-gated daemon stamp gating (zero idle SQLite forks), and one-shot `mxtp run` sync.

## Gaps
- Two-way push synchronization from Mixtape back to T3 Code (intentionally backup-only).

## Gotchas
- `POST /api/routines/sync` strictly binds `snapshot.Machine` (and every routine's `Config.Machine`) to the authenticated paired machine's name, returning `403 Forbidden` on mismatch.
- `gate.sh` is always written and backed up as non-executable `0644`; Mixtape never executes backed-up gate scripts.
- `DELETE /api/admin/routines/{slug}` prunes the deleted slug from every matching `<stateDir>/routines/<source-key>.json` under that source's lock (re-loading fresh when `routine.toml` was hand-edited, malformed, or pointed at a different machine) so concurrent `POST /api/routines/sync` never races on state files.
