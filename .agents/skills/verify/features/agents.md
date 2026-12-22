# Agent Workspaces

External agent workspace backup & inspection for Mixtape (`<knowledge>/workspaces/<slug>/`) — storing `workspace.toml`, `INSTRUCTIONS.md`, `memory/**/*.md`, `channels/**/*.md`, `routines/**/*.md`, `mcp-servers.md`, and `skills.md` in Knowledge git with out-of-git three-way sync baselines under `<stateDir>/agents/<slug>.json`, read-only OpenBot SQLite + workspace collection, Hub Web UI & offline Mixtape Desktop `localui` views (`/agents`, `/agents/{slug}`, grouped `?scope=agent:<slug>` on `/instructions` and `/memory`), `mxtp agents` CLI parity, and read-only Core MCP tools (`mixtape:read` safe).

## Routes
- `GET /agents` (Hub Web UI & offline Desktop `localui`)
- `POST /agents/connect` (Hub Web UI, CSRF-protected)
- `POST /agents/import-discovered` (Hub Web UI, CSRF-protected batch discovery import)
- `POST /agents/signin/probe` (Hub Web UI, CSRF-protected + `NoCompress` remote platform probe)
- `POST /agents/signin/import` (Hub Web UI, CSRF-protected remote platform batch import & initial sync)
- `GET /agents/{slug}` (Hub Web UI & offline Desktop `localui`, `?tab=identity|memory|skills|routines|mcp|files&file=<relpath>`)
- `GET /agents/{slug}/bundle.zip` (Hub Web UI, owner session + `NoCompress` portable `.zip` export)
- `GET /agents/{slug}/migrate` (Hub Web UI redirect to non-JS migration fallback)
- `POST /agents/{slug}/migrate/preview` (Hub Web UI, CSRF-protected 3-bucket compatibility preview)
- `POST /agents/{slug}/migrate` (Hub Web UI, CSRF-protected cross-platform migration)
- `POST /agents/{slug}/migrate/undo` (Hub Web UI, CSRF-protected compensating git undo)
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
- `POST /api/admin/agents/{slug}/conflicts/resolve`
- `POST /api/admin/agents/{slug}/push/preview`
- `POST /api/admin/agents/{slug}/push`

## Sub-features
- **Workspace config & git layout**: `<knowledge>/workspaces/<slug>/workspace.toml` (provider `openbot|grokbot|muse`, defaults to `mode = "backup"` with opt-in `two-way` via `POST /api/admin/agents/{slug}/mode` requiring owner passkey confirmation, optional `display_name`, `machine`, `endpoint`, `secret_key` keystore key name, `external_id`, `model`, `provider_name`, `poll_interval_secs`, `allow_tailnet`). Indexed Markdown files are strictly top-level `*.md`, `memory/**/*.md`, `channels/**/*.md`, and `routines/**/*.md` within subdirectory depth `<= 4` (case-insensitive `.md`, zero dot-prefixed segments).
- **Backup-only paired machine sync (`POST /api/agents/sync`)**: Authenticated via paired machine bearer token, serialized per workspace slug, bounded at 4 MiB JSON body and 500 Markdown files, rejecting non-Markdown or out-of-layout paths with `400 Bad Request`. Runs deterministic three-way reconciliation (`internal/core/agents/reconcile.go`) in `backup` mode: never overwrites local hand-edits (records conflicts instead), never deletes local backups (marks `RemoteRemoved` only on complete inventories), refuses secret-bearing files via `secret.FirstLine`, commits atomically with `Mixtape-Change: agent-sync` and `Mixtape-Agent: <slug>` trailers, and persists `<stateDir>/agents/<slug>.json` (`0600`) without ever resurrecting deleted workspace state.
- **OpenBot read-only collector (`internal/agents/openbot.go`)**: Opens `openbot.db` read-only via `sqlite3 -init /dev/null -bail -readonly -json` with strict symlink/non-regular refusal on `openbot.db` and its `-wal`, `-shm`, and `-journal` sidecars (never falling back to `immutable=1` while any sidecar exists). Collects agent/channel routines and triggers (`projection_agent_routines`, `projection_channel_routines`, `projection_routine_triggers`, `projection_channel_routine_triggers`) into `routines/*.md` using strict non-secret column allowlists (with a narrower trigger allowlist); explicitly excludes all webhook tables (`projection_routine_webhooks`, `projection_channel_routine_webhooks`, `projection_webhook_*`) and never queries `headers_json`, `env_json`, `webhook_token`, `webhook_secret`, or auth/secret columns; redacts multiline PEM private keys (including `#`, `//`, and `>` prefixed blocks) and multiline logical/backslash/single- & double-quoted/triple-quoted/heredoc (including `<<\EOF` and `<<-\EOF`) secrets via shared `secret.RedactFailClosed` (`internal/core/secret/redact.go`), failing closed with `CompleteInventory = false` if redaction is ambiguous; degrades with `CompleteInventory = false` when `openbot.db` is missing or contains zero recognized `projection_*` tables.
- **Admin JSON & CLI parity (`mxtp agents`)**:
  - `mxtp agents list [--provider <kind>] [--json]` → `GET /api/admin/agents`
  - `mxtp agents show <slug> [--file <relpath>] [--json]` → `GET /api/admin/agents/{slug}`
  - `mxtp agents connect <slug> --provider <kind> [--display-name ...] [--machine ...] [--endpoint ...] [--secret-key ...] [--external-id ...] [--model ...] [--provider-name ...] [--poll-interval N] [--allow-tailnet] [--json]` → `POST /api/admin/agents`
  - `mxtp agents remove <slug> [--json]` → `DELETE /api/admin/agents/{slug}`
  - `mxtp agents sync [--slug <slug>] [--data-dir <dir>] [--workspace-dir <dir>] [--external-id <id>] [--sqlite3 <bin>] [--json]` (local paired-machine collector → `POST /api/agents/sync`, plus opt-in `[[agents]]` daemon polling in `client.toml`).
- **Hub Web UI & Offline Desktop `localui` (Phase 1C — Read-Only Backup & Visibility)**:
  - Left rail **Agents** entry (after **Machines**) with a distinct hexagonal-core persistent-agent SVG icon (`IconPersistentAgent`, separate from the opt-in Subagents robot head).
  - `/agents` lists connected agent workspaces with provider, `Backup (read-only)` badge, live sync state (`Synced`/`Pending`/`Error`/`Conflict`), last sync timestamp, file count, and sanitized error text (redacting raw paths, tokens, and URL credentials), plus an empty state and guided Connect Agent form (`POST /agents/connect`, CSRF-protected, SSRF-validated via `coreagents.ValidateEndpointWithOptions` with explicit Tailscale HTTP toggle, keystore key name only, `Backup only (read-only)` sync mode, and collapsible `Advanced / CLI` snippet disclosure).
  - `/agents/{slug}` displays workspace metadata, sync status, backed-up Markdown file browser (`SOUL.md`, `IDENTITY.md`, `USER.md`, `AGENTS.md`, `INSTRUCTIONS.md`, `TOOLS.md`, `MEMORY.md`, `memory/*.md`, `channels/*.md`, `routines/*.md`, `skills.md`, `mcp.md`), sanitized Markdown preview (`RenderMarkdown`) with `ValidateIndexedMarkdownPath` + `safefs.OpenRootNoSymlinkAncestors` symlink-safe reads, `Synced backup (read-only)` indicator, and CSRF-protected Disconnect confirmation (`POST /agents/{slug}/remove`).
  - Grouped Scope Picker (`<optgroup>` for `Global`, `Projects`, `Agents`) on `/instructions` and `/memory` keeps `?scope=global` and `?scope=project:<slug>` backward-compatible and renders `?scope=agent:<slug>` read-only with a link to `/agents/<slug>`, explicitly refusing mutating POSTs (`405 Method Not Allowed`).
  - Offline Mixtape Desktop `localui` (`desktop/internal/localui/`) loads `workspaces/` read-only from the local Knowledge mirror and renders `/agents`, `/agents/{slug}`, and `?scope=agent:<slug>` while preserving `GET`/`HEAD`-only, zero cookies, strict CSP, symlink refusal, and `CGO_ENABLED=0` daemon dep purity.
- **Read-only Core MCP tools (`/gateway/mixtape`, `/mcp`)**:
  - `list_agent_workspaces` (`provider` optional filter) — lists connected workspaces, counts, flags, and sync summaries without ever reading or returning keystore secret values.
  - `read_agent_workspace` (`slug`, optional `file`) — returns workspace config, indexed Markdown file inventory, sync state, and optional file contents (`workspace.toml` or any indexed workspace Markdown file).
  - `list_discovered_agents` (`provider`, `machine` optional filters) — lists unimported discovered external agents across paired machines (metadata + aggregate counts only).
  - `preview_agent_migration` (`slug`, `target`, optional `mode`, `target_slug`, `categories`) — previews a read-only cross-platform migration plan with compatibility buckets, secret blocks, relink notices, and `plan_hash`.
  - All 4 tools are safe under OAuth 2.1 `mixtape:read` scope; mutating agent operations stay owner-only and are never exposed on Core MCP. Dreaming read paths observe workspaces read-only.

## How to get to it (user POV)
- Hub Web UI & Mixtape Desktop (offline `localui`): Left rail → **Agents** (`/agents`, `/agents/{slug}`), or **Showing** scope picker → **Agents** group on `/instructions` and `/memory` (`?scope=agent:<slug>`).
- Terminal (CLI token after `mxtp login <hub-url>`): `mxtp agents list|show|connect|remove`.
- Paired machine (opt-in local backup): `mxtp agents sync --slug <slug> --data-dir <dir>` or configure `[[agents]]` in `~/.config/mixtape/client.toml` for `mxtp daemon`.
- Built-in Core MCP (`/gateway/mixtape`, `/mcp`): `list_agent_workspaces` and `read_agent_workspace`.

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
- `internal/client/agents_test.go` — `client.toml` `[[agents]]` parsing/round-trip, duplicate-slug rejection, `mxtp agents` admin CLI, and local sync E2E.

- `internal/web/agents_test.go` — Hub Web UI empty/populated `/agents`, Connect validation/SSRF/CSRF/Tailnet, error sanitization, `/agents/{slug}` file browsing + traversal/symlink refusal, Disconnect, and grouped `?scope=agent:<slug>` read & `405` write-refusal on `/instructions` & `/memory`.
- `internal/webviews/local_mode_test.go`, `internal/webviews/templates_test.go`, `internal/webviews/assets_icons_test.go` — Offline local builders, distinct persistent-agent icon, strict CSP/no-inline-style template validation, error sanitization, and grouped scope normalization.
- `desktop/internal/localui/localui_test.go` — Offline Desktop `localui` read-only `/agents`, `/agents/{slug}`, traversal refusal, and grouped `?scope=agent:<slug>` rendering under `GET`/`HEAD`-only + zero-cookie + strict CSP invariants.
- `e2e/journeys/agents.spec.mjs` — Real Playwright E2E journey across Desktop (`1440×900`) and Phone (`390×844`) in Light & Dark themes: empty `/agents`, guided Connect Agent form, live paired-machine `POST /api/agents/sync` + XSS sanitization, populated `/agents`, `/agents/{slug}` file browsing, grouped `<optgroup>` scope picker on `/instructions` & `/memory`, Disconnect confirmation, zero console/page/CSP errors, and zero horizontal overflow.

## Gaps
- Hub Web UI / Desktop UI controls for discovery, cross-platform migration, and opt-in two-way push (Phase 2 Slice 3) plus the paired-machine local push worker (Phase 2 Slice 4); `/api/admin/agents/{slug}/mode`, `/push/preview`, `/push`, `/pending-pushes`, and `/push-ack` are live in Slice 2.

## Gotchas
- `POST /api/agents/sync` accepts only Markdown files matching `store.LoadWorkspaces` (`*.md`, `memory/**/*.md`, `channels/**/*.md`, `routines/**/*.md` within depth 4) and returns `400 Bad Request` for any non-Markdown, hidden dot-prefixed, or out-of-layout path.
- `secret_key` in `workspace.toml` names a keystore key only — never a raw credential — and neither `/api/admin/agents*` nor Core MCP tools ever read or return keystore secret values.
- `DELETE /api/admin/agents/{slug}` serializes with concurrent `POST /api/agents/sync` on the same slug and deletes `<stateDir>/agents/<slug>.json`; failed syncs never resurrect a deleted workspace's state file.
