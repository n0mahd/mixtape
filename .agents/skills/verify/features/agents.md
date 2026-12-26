# Agent Workspaces

External agent workspace backup & inspection for Mixtape (`<knowledge>/workspaces/<slug>/`) — storing `workspace.toml`, `INSTRUCTIONS.md`, `memory/**/*.md`, `channels/**/*.md`, `routines/**/*.md`, `mcp-servers.md`, and `skills.md` in Knowledge git with out-of-git three-way sync baselines under `<stateDir>/agents/<slug>.json`, read-only OpenBot SQLite + workspace collection, Hub Web UI & offline Mixtape Desktop `localui` views (`/agents`, `/agents/{slug}`, grouped `?scope=agent:<slug>` on `/instructions` and `/memory`), `mxtp agents` CLI parity, and read-only Core MCP tools (`mixtape:read` safe).

## Routes
- `GET /agents` (Hub Web UI & offline Desktop `localui`)
- `POST /agents/connect` (Hub Web UI, CSRF-protected)
- `GET /agents/import-discovered` (405 `Allow: POST`)
- `POST /agents/import-discovered` (Hub Web UI, CSRF-protected batch discovery import)
- `GET /agents/signin/probe` (405 `Allow: POST`)
- `POST /agents/signin/probe` (Hub Web UI, CSRF-protected + `NoCompress` remote platform probe)
- `GET /agents/signin/import` (405 `Allow: POST`)
- `POST /agents/signin/import` (Hub Web UI, CSRF-protected remote platform batch import & initial sync)
- `GET /agents/{slug}` (Hub Web UI & offline Desktop `localui`, `?tab=identity|memory|skills|routines|mcp|files&file=<relpath>`)
- `GET/HEAD /agents/{slug}/avatar` (Hub Web UI & offline Desktop `localui`, safe raster or deterministic Bloub/color SVG avatar serving with `nosniff` + `sandbox` CSP)
- `GET /agents/{slug}/bundle.zip` (Hub Web UI, owner session + `NoCompress` portable `.zip` export)
- `GET /agents/{slug}/migrate` (Hub Web UI redirect to non-JS migration fallback)
- `GET /agents/{slug}/migrate/preview` (405 `Allow: POST`)
- `POST /agents/{slug}/migrate/preview` (Hub Web UI, CSRF-protected 3-bucket compatibility preview)
- `POST /agents/{slug}/migrate` (Hub Web UI, CSRF-protected cross-platform migration)
- `GET /agents/{slug}/migrate/undo` (405 `Allow: POST`)
- `POST /agents/{slug}/migrate/undo` (Hub Web UI, CSRF-protected compensating git undo)
- `GET /agents/{slug}/mode` (405 `Allow: POST`)
- `POST /agents/{slug}/mode` (Hub Web UI, CSRF + owner passkey verified `backup` ↔ `two-way`; `confirm=1` required for upgrade; local OpenBot permits `INSTRUCTIONS.md`-only push + native skills placement while `openbot.db` stays read-only)
- `GET /agents/{slug}/skills` (405 `Allow: POST`)
- `POST /agents/{slug}/skills` (Hub Web UI, CSRF + owner session per-agent Mixtape skills picker save via `SetAgentWorkspaceSkills`; redirects `303 See Other` to `/agents/{slug}?tab=skills&skills_saved=1`)
- `GET /agents/{slug}/conflicts/resolve` (405 `Allow: POST`)
- `POST /agents/{slug}/conflicts/resolve` (Hub Web UI, CSRF-protected `keep-local` / `keep-remote` with local-delete guard)
- `GET /agents/{slug}/push/preview` (405 `Allow: POST`)
- `POST /agents/{slug}/push/preview` (Hub Web UI, CSRF-protected `PlanHash` preview for JS modal & non-JS fallback)
- `GET /agents/{slug}/push` (405 `Allow: POST`)
- `POST /agents/{slug}/push` (Hub Web UI, CSRF-protected `PlanHash`-bound remote push or paired-machine queue enqueue)
- `GET /agents/{slug}/remove` (405 `Allow: POST`)
- `POST /agents/{slug}/remove` (Hub Web UI, CSRF-protected)
- `GET /instructions?scope=agent:<slug>` & `GET /memory?scope=agent:<slug>` (Hub Web UI & offline Desktop `localui`, read-only; mutating POSTs targeting `agent:` scopes return `405 Method Not Allowed`)
- `POST /api/agents/sync`
- `GET /api/agents/pending-pushes`
- `POST /api/agents/push-ack`
- `GET /api/admin/agents`
- `POST /api/admin/agents`
- `GET /api/admin/agents/discovered`
- `POST /api/admin/agents/probe`
- `POST /api/admin/agents/batch-connect`
- `GET /api/admin/agents/{slug}`
- `DELETE /api/admin/agents/{slug}`
- `POST /api/admin/agents/{slug}/sync-remote`
- `POST /api/admin/agents/{slug}/migrate/preview`
- `POST /api/admin/agents/{slug}/migrate`
- `POST /api/admin/agents/{slug}/migrate/undo`
- `GET /api/admin/agents/{slug}/bundle.zip`
- `POST /api/admin/agents/{slug}/mode`
- `PUT /api/admin/agents/{slug}/skills`
- `POST /api/admin/agents/{slug}/conflicts/resolve`
- `POST /api/admin/agents/{slug}/push/preview`
- `POST /api/admin/agents/{slug}/push`

## Sub-features
- **Workspace config & git layout**: `<knowledge>/workspaces/<slug>/workspace.toml` (provider `openbot|grokbot|muse|dot`, defaults to `mode = "backup"` with opt-in `two-way` via `POST /api/admin/agents/{slug}/mode` requiring owner passkey confirmation — `dot` stays strictly `backup` / MCP push with `CanPull: false, CanPush: false`; optional `display_name`, `machine`, `endpoint`, `secret_key` keystore key name, `external_id`, `model`, `provider_name`, `poll_interval_secs`, `allow_tailnet`, `paused`, `migrated_to`, `avatar_color`, `avatar_variant`, `avatar_file`, `skills`). Indexed Markdown files are strictly top-level `*.md`, `memory/**/*.md`, `channels/**/*.md`, and `routines/**/*.md` within subdirectory depth `<= 4` (case-insensitive `.md`, zero dot-prefixed segments).
- **Backup-only paired machine sync (`POST /api/agents/sync`)**: Authenticated via paired machine bearer token, serialized per workspace slug, bounded at 4 MiB JSON body and 500 Markdown files, rejecting non-Markdown or out-of-layout paths with `400 Bad Request`. Runs deterministic three-way reconciliation (`internal/core/agents/reconcile.go`) in `backup` mode: syncs renamed upstream `display_name` into `workspace.toml` on pull, never overwrites local hand-edits (records conflicts instead), never deletes local backups (marks `RemoteRemoved` only on complete inventories), refuses secret-bearing files via `secret.FirstLine`, commits atomically with `Mixtape-Change: agent-sync` and `Mixtape-Agent: <slug>` trailers, and persists `<stateDir>/agents/<slug>.json` (`0600`) without ever resurrecting deleted workspace state.
- **OpenBot read-only collector (`internal/agents/openbot.go`)**: Opens `openbot.db` read-only via `sqlite3 -init /dev/null -bail -readonly -json` with automatic pure-Go read-only SQLite + WAL fallback when `sqlite3` is absent, and strict symlink/non-regular refusal on `openbot.db` and its `-wal`, `-shm`, and `-journal` sidecars (never falling back to `immutable=1` while any sidecar exists). Collects agent/channel routines and triggers (`projection_agent_routines`, `projection_channel_routines`, `projection_routine_triggers`, `projection_channel_routine_triggers`) into `routines/*.md` using strict non-secret column allowlists (with a narrower trigger allowlist); explicitly excludes all webhook tables (`projection_routine_webhooks`, `projection_channel_routine_webhooks`, `projection_webhook_*`) and never queries `headers_json`, `env_json`, `webhook_token`, `webhook_secret`, or auth/secret columns; redacts multiline PEM private keys (including `#`, `//`, and `>` prefixed blocks) and multiline logical/backslash/single- & double-quoted/triple-quoted/heredoc (including `<<\EOF` and `<<-\EOF`) secrets via shared `secret.RedactFailClosed` (`internal/core/secret/redact.go`), failing closed with `CompleteInventory = false` if redaction is ambiguous; degrades with `CompleteInventory = false` when `openbot.db` is missing or contains zero recognized `projection_*` tables.
- **Admin JSON & CLI parity (`mxtp agents`)**:
  - `mxtp agents list [--provider <kind>] [--json]` → `GET /api/admin/agents`
  - `mxtp agents show <slug> [--file <relpath>] [--json]` → `GET /api/admin/agents/{slug}`
  - `mxtp agents connect <slug> --provider <kind> [--display-name ...] [--machine ...] [--endpoint ...] [--secret-key ...] [--external-id ...] [--model ...] [--provider-name ...] [--poll-interval N] [--allow-tailnet] [--json]` → `POST /api/admin/agents`
  - `mxtp agents remove <slug> [--json]` → `DELETE /api/admin/agents/{slug}`
  - `mxtp agents discovered|import-discovered|probe|migrate|migrate-undo|export|push` (full Phase 2 CLI parity)
  - `mxtp agents sync [--slug <slug>] [--data-dir <dir>] [--workspace-dir <dir>] [--external-id <id>] [--sqlite3 <bin>] [--json]` (local paired-machine collector → `POST /api/agents/sync`, plus opt-in `[[agents]]` daemon polling in `client.toml`; daemon skips `dot` workspaces).
- **Hub Web UI & Offline Desktop `localui` (Phase 1C + Phase 2 Flows 1A–4)**:
  - Left rail **Agents** entry (after **Machines**) with a distinct hexagonal-core persistent-agent SVG icon (`IconPersistentAgent`) and **no `.nav-badge` count pill** (Home's conditional **Agents** tile still displays `len(cat.Workspaces)`).
  - **OpenBot Bloub avatars & mobile tab framing**: `GET/HEAD /agents/{slug}/avatar` serves safe raster or deterministic `bloub-<shape>-<expression>-<style>` SVG avatars (`internal/core/agents/bloub.go`) rendered unboxed via `.has-bloub-avatar`; on phones, `/agents/{slug}` tabs scroll cleanly inside `.tabs-scroll > .segmented` without clipping `MCP`/`Files`.
  - **Flow 1A (Paired-machine Discovery Cards)** and **Flow 1B (Direct Platform Sign-In)**: `/agents` surfaces grouped discovery cards (`POST /agents/import-discovered`) with batch checkbox import and `Open <Agent>` confirmation banner, plus a 3-step remote platform sign-in modal (`POST /agents/signin/probe` with `NoCompress` + `POST /agents/signin/import`, write-only wiped `[]byte` keystore token storage, zero token echo in HTML/DOM).
  - **Flow 2 (Tabbed Inspector)** and **Flow 3 (Migration Wizard & Portable Bundle)**: `/agents/{slug}` provides segmented `Identity`, `Memory`, `Skills`, `Routines`, `MCP`, and `Files` tabs with `BodyWithheld` secret withholding, a 3-step Migration Wizard (`POST /agents/{slug}/migrate/preview`, `/migrate`, `/migrate/undo`) with live 3-bucket compatibility preview and 1-click compensating git undo, and deterministic secret-free `.zip` export (`GET /agents/{slug}/bundle.zip`).
  - **Flow 4 (Opt-In Two-Way Sync, Per-Agent Skills Picker, `PlanHash`-Bound Push & Conflict Resolution)**: `/agents/{slug}` displays a mode status pill (`Backup (read-only)` vs `Two-way sync`), explicit `confirm=1` opt-in upgrade (`POST /agents/{slug}/mode`, with provider-specific scope copy and collapsible `Advanced: client.toml` `allow_push = true` disclosure for paired-machine local OpenBot, GrokBot, and Muse agents; local OpenBot pushes `INSTRUCTIONS.md` and selected Mixtape skills natively while memories, routines, and `openbot.db` stay strictly read-only backup), an in-tab **Mixtape skills** picker inside `/agents/{slug}?tab=skills` (`POST /agents/{slug}/skills`, read-only with `Sign in to manage` / `Manage on Hub` when signed out or in offline `LocalMode`), Open Conflicts panel (`POST /agents/{slug}/conflicts/resolve`, disabling `Keep Mixtape` on local-delete conflicts where `LocalSHA256 == ""`), and `Review changes` + `PlanHash`-bound **Review & send changes** modal (`[data-push-modal]`, guarded in `mixtape.js` `isBlocked()` against SSE live reload, plus full non-JS progressive fallback).
  - **Dual-consent paired-machine push & native skills worker (`internal/client/agents.go`)**: Polls `GET /api/agents/pending-pushes` ONLY when at least one explicit `[[agents]]` entry in `client.toml` has `allow_push = true`, enforces dual consent (`allow_push = true` locally + `mode = "two-way"` in synced `workspaces/<slug>/workspace.toml`), restricts local OpenBot push strictly to `INSTRUCTIONS.md` → `<workspacePath>/AGENTS.md` (or existing `CLAUDE.md`) while keeping `openbot.db` read-only, re-verifies `secret.FirstLine` before touching disk, applies strictly managed Markdown files via `OpenBotProvider.Push` / `GrokBotLocalProvider.Push` / `MuseLocalProvider.Push` with `0600` pre-overwrite backups under `~/.local/state/mixtape-client/replaced/agents/<slug>/` and `0644` target writes, materializes/prunes assigned per-agent native skills (`.claude/skills` / `.agents/skills` for OpenBot, `skills/` for GrokBot/Muse) with `.mixtape-managed.json` ownership and `.openbot-managed.json` / `.openbot/skills-lock.json` non-clobber guards, and ACKs every push via `POST /api/agents/push-ack` with applied file hashes or secret-free/path-free errors.
  - Grouped Scope Picker (`<optgroup>` for `Global`, `Projects`, `Agents`) on `/instructions` and `/memory` keeps `?scope=global` and `?scope=project:<slug>` backward-compatible and renders `?scope=agent:<slug>` read-only with a link to `/agents/<slug>`, explicitly refusing mutating POSTs (`405 Method Not Allowed`).
  - Offline Mixtape Desktop `localui` (`desktop/internal/localui/`) loads `workspaces/` read-only from the local Knowledge mirror and renders `/agents`, `/agents/{slug}` (with read-only mode pill, open conflict count when present, and `"Manage on Hub"` hand-off), and `?scope=agent:<slug>` while preserving `GET`/`HEAD`-only, zero cookies, strict CSP, symlink refusal, and `CGO_ENABLED=0` daemon dep purity.
- **Core MCP tools (`/gateway/mixtape`, `/mcp`)**:
  - `list_agent_workspaces` (`provider` optional filter: `openbot|grokbot|muse|dot`) — lists connected workspaces, counts, flags, and sync summaries without ever reading or returning keystore secret values.
  - `read_agent_workspace` (`slug`, optional `file`) — returns workspace config, indexed Markdown file inventory, sync state, and optional file contents (`workspace.toml` or any indexed workspace Markdown file).
  - `list_discovered_agents` (`provider`, `machine` optional filters) — lists unimported discovered external agents across paired machines (metadata + aggregate counts only).
  - `preview_agent_migration` (`slug`, `target`: `openbot|grokbot|muse|dot|mixtape-global`, optional `mode`, `target_slug`, `categories`) — previews a read-only cross-platform migration plan with compatibility buckets, secret blocks, relink notices, and `plan_hash`.
  - `backup_agent_workspace` (write-scoped; hidden from `tools/list` and refused under `mixtape:read` OAuth scope) — creates or updates a `provider = "dot"` (`mode = "backup"`) workspace under `<knowledge>/workspaces/<slug>/` with allowlisted Markdown files (`INSTRUCTIONS.md`, `memory/**/*.md`, `routines/**/*.md`, `skills.md`, `mcp-servers.md` within depth `<= 4`, no hidden segments; capped at `512 KiB` per file and `8 MiB` total), incremental default (`replace_missing = false`) or full mirror (`replace_missing = true`), strict provider-isolation refusal against overwriting non-`dot` workspaces, pre-write `core/secret` + `core/scan` secret rejection with zero secret leakage, atomic `Mixtape-Change: mcp` git commit, `AgentStates` sync timestamp update, and Hub HTML micro-cache bump.
  - Guided **Connect Dot via MCP** panel on `/agents?connect=1&provider=dot` showing `<hub>/mcp` with 1-click **Copy URL**, collapsible `mxtp mcp-stdio` local computer disclosure, optional pre-registration, and 1-click **Copy backup prompt**; connected Dot cards and `/agents/{slug}` show `Dot` + `MCP push` provenance, full file browser, read-only `"MCP live"` notice on the Skills tab (instead of the Mixtape skills picker), `.zip` export, and `Migrate / Copy` while hiding pull-only remote URL/poll controls.
  - Read-only tools stay safe under OAuth 2.1 `mixtape:read` scope (and `list_routines` / `read_routine` also serve workspace `routines/**/*.md` via `scope: "agent:<slug>"`); owner-only mutations (applying migrations, remote probes, sync mode changes, hub pushes) stay owner-only and are never exposed on Core MCP. Dreaming read paths observe workspaces read-only.

## How to get to it (user POV)
- Hub Web UI & Mixtape Desktop (offline `localui`): Left rail → **Agents** (`/agents`, `/agents/{slug}`), or **Showing** scope picker → **Agents** group on `/instructions` and `/memory` (`?scope=agent:<slug>`).
- Terminal (CLI token after `mxtp login <hub-url>`): `mxtp agents list|show|connect|remove|discovered|import-discovered|probe|migrate|migrate-undo|export|push`.
- Paired machine (opt-in local backup): `mxtp agents sync --slug <slug> --data-dir <dir>` or configure `[[agents]]` in `~/.config/mixtape/client.toml` for `mxtp daemon`.
- Built-in Core MCP (`/gateway/mixtape`, `/mcp`): `list_agent_workspaces`, `read_agent_workspace`, `list_discovered_agents`, `preview_agent_migration`, `backup_agent_workspace` (write-scoped), plus `list_routines`/`read_routine`.

## Driving it with control-mixtape

Preconditions:
- Isolated world launched (`control-mixtape launch --run-id agents-check`) and `control-mixtape doctor --run-id agents-check` passed.

- **Connect, sync, inspect, and remove an OpenBot workspace**:
  1. Connect via CLI: `control-mixtape hub-cli --run-id agents-check agents connect openbot-demo --provider openbot --display-name "Demo Bot" --json` and confirm `<knowledge>/workspaces/openbot-demo/workspace.toml` is committed in git.
  2. Run a paired-machine sync against a seeded temporary OpenBot data dir: `control-mixtape mxtp --run-id agents-check agents sync --slug openbot-demo --data-dir <tmp-openbot-dir> --json` and verify git log contains `Mixtape-Change: agent-sync` and `Mixtape-Agent: openbot-demo`, zero secret bytes landed in git, and `<stateDir>/agents/openbot-demo.json` exists with mode `0600`.
  3. Read back via CLI (`mxtp agents list --json`, `mxtp agents show openbot-demo --file INSTRUCTIONS.md`) and Core MCP (`list_agent_workspaces`, `read_agent_workspace`).
  4. Remove via CLI (`mxtp agents remove openbot-demo --json`) and verify both `<knowledge>/workspaces/openbot-demo/` and `<stateDir>/agents/openbot-demo.json` are deleted.

## Journeys
- `internal/core/secret/redact_test.go` — Shared fail-closed multiline secret redactor (`RedactFailClosed`): terminated/unterminated/comment-prefixed PEM blocks, logical/backslash (odd vs even), single-/double-/triple-quoted multiline assignments, benign prose apostrophe preservation, POSIX heredocs (`<<EOF`, `<<-`, `<<\EOF`, `<<-\EOF`), fail-closed ambiguous inputs, and marker validation.
- `internal/core/agents/agents_test.go` — Pure config parsing/formatting, endpoint SSRF checks, Markdown layout validation (including `routines/**/*.md`), three-way reconciliation matrix, and conflict/secret refusal.
- `internal/store/workspaces_test.go` — Symlink-refused `LoadWorkspaces` walker, depth/budget caps, `routines/**/*.md` indexing, and case-insensitive `.md` indexing.
- `internal/agents/openbot_test.go` — OpenBot SQLite + workspace collector, routine/trigger collection (`routines/*.md`), narrower trigger allowlist & webhook table/token exclusion, multiline PEM & continued-secret redaction, `-wal`/`-shm`/`-journal` symlink/FIFO refusal, `immutable=1` guard, and partial-inventory safety.
- `internal/agents/state_store_test.go` — Atomic `0600` `<stateDir>/agents/<slug>.json` persistence and symlink refusal.
- `internal/hubapi/agents_test.go` — Admin CRUD, `/api/agents/sync` backup reconciliation, disallowed path `400` rejection, concurrent sync+delete `-race` safety, and OAuth 2.1 `mixtape:read` Core MCP verification.
- `internal/client/agents_test.go` — `client.toml` `[[agents]]` (including `allow_push = true` round-trip), duplicate-slug rejection, `mxtp agents` admin CLI, local sync E2E, opt-in dual-consent client push worker tests (zero poll when disabled, `allow_push = false` / `mode = "backup"` / non-`INSTRUCTIONS.md` OpenBot / secret / symlink refusals, local OpenBot `INSTRUCTIONS.md`-only push + native skills sync, daemon skipping `dot` workspaces, `0600` `replaced/agents/<slug>/` backups, and `POST /api/agents/push-ack` round-trip).
- `internal/web/agents_test.go` — Hub Web UI empty/populated `/agents`, Connect validation/SSRF/CSRF/Tailnet, error sanitization, `/agents/{slug}` file browsing + traversal/symlink refusal, Disconnect, grouped `?scope=agent:<slug>` read & `405` write-refusal on `/instructions` & `/memory`, Flow 4 two-way mode (`confirm=1`, local OpenBot `INSTRUCTIONS.md`-only two-way UI + per-agent skills picker, `405` GET guards, CSRF), conflict resolution (including local-delete guard), OpenAI Dot connect/detail UI, and `PlanHash`-bound push preview/execute tests.
- `internal/webviews/local_mode_test.go`, `internal/webviews/templates_test.go`, `internal/webviews/assets_icons_test.go` — Offline local builders (including read-only mode pill & open conflict counts), distinct persistent-agent icon, strict CSP/no-inline-style template validation, `mixtape.js` `isBlocked()` guards for `[data-signin-modal]`, `[data-migrate-modal]`, and `[data-push-modal]`, error sanitization, and grouped scope normalization.
- `desktop/internal/localui/localui_test.go` — Offline Desktop `localui` read-only `/agents`, `/agents/{slug}`, traversal refusal, and grouped `?scope=agent:<slug>` rendering under `GET`/`HEAD`-only + zero-cookie + strict CSP invariants.
- `e2e/journeys/agents.spec.mjs` — Real Playwright E2E suite across Desktop (`1440×900`) and Phone (`390×844`) in Light & Dark themes covering Phase 1C (empty, manual connect, paired-machine sync + XSS sanitization, grouped scopes, disconnect), all 4 Phase 2 journeys (Flow 1A discovery import, Flow 1B direct platform sign-in against local mock server with zero token echo, Flow 2 tabbed inspector + `BodyWithheld`, Flow 3 3-step migration wizard + `.zip` bundle download + 1-click Undo, Flow 4 opt-in two-way mode switch + `PlanHash`-bound Push modal + Conflict resolution with local-delete guard), and T-153 OpenBot Bloub avatar / mobile tab framing, zero console/page/CSP errors, and zero horizontal overflow.

## Gaps
- None known for Phase 1 or Phase 2 (all Flows 1A–4, dual-consent push worker, Hub Web UI, offline Desktop `localui`, CLI, Core MCP, and Playwright E2E coverage are shipped).

## Gotchas
- `POST /api/agents/sync` accepts only Markdown files matching `store.LoadWorkspaces` (`*.md`, `memory/**/*.md`, `channels/**/*.md`, `routines/**/*.md` within depth 4) and returns `400 Bad Request` for any non-Markdown, hidden dot-prefixed, or out-of-layout path.
- `secret_key` in `workspace.toml` names a keystore key only — never a raw credential — and neither `/api/admin/agents*` nor Core MCP tools ever read or return keystore secret values.
- `DELETE /api/admin/agents/{slug}` serializes with concurrent `POST /api/agents/sync` on the same slug and deletes `<stateDir>/agents/<slug>.json`; failed syncs never resurrect a deleted workspace's state file.
