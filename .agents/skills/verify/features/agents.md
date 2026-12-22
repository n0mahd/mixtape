# Agent Workspaces

External agent workspace backup & inspection for Mixtape (`<knowledge>/workspaces/<slug>/`) — storing `workspace.toml`, `INSTRUCTIONS.md`, `memory/**/*.md`, `channels/**/*.md`, `mcp-servers.md`, and `skills.md` in Knowledge git with out-of-git three-way sync baselines under `<stateDir>/agents/<slug>.json`, read-only OpenBot SQLite + workspace collection, `mxtp agents` CLI parity, and read-only Core MCP tools (`mixtape:read` safe).

## Routes
- `POST /api/agents/sync`
- `GET /api/admin/agents`
- `POST /api/admin/agents`
- `GET /api/admin/agents/{slug}`
- `DELETE /api/admin/agents/{slug}`

## Sub-features
- **Workspace config & git layout**: `<knowledge>/workspaces/<slug>/workspace.toml` (provider `openbot|grokbot|muse`, `mode = "backup"` enforced in Phase 1, optional `display_name`, `machine`, `endpoint`, `secret_key` keystore key name, `external_id`, `model`, `provider_name`, `poll_interval_secs`, `allow_tailnet`). Indexed Markdown files are strictly top-level `*.md`, `memory/**/*.md`, and `channels/**/*.md` within subdirectory depth `<= 4` (case-insensitive `.md`, zero dot-prefixed segments).
- **Backup-only paired machine sync (`POST /api/agents/sync`)**: Authenticated via paired machine bearer token, serialized per workspace slug, bounded at 4 MiB JSON body and 500 Markdown files, rejecting non-Markdown or out-of-layout paths with `400 Bad Request`. Runs deterministic three-way reconciliation (`internal/core/agents/reconcile.go`) in `backup` mode: never overwrites local hand-edits (records conflicts instead), never deletes local backups (marks `RemoteRemoved` only on complete inventories), refuses secret-bearing files via `secret.FirstLine`, commits atomically with `Mixtape-Change: agent-sync` and `Mixtape-Agent: <slug>` trailers, and persists `<stateDir>/agents/<slug>.json` (`0600`) without ever resurrecting deleted workspace state.
- **OpenBot read-only collector (`internal/agents/openbot.go`)**: Opens `openbot.db` read-only via `sqlite3 -init /dev/null -bail -readonly -json` with strict symlink/non-regular refusal on `openbot.db` and its `-wal`, `-shm`, and `-journal` sidecars (never falling back to `immutable=1` while any sidecar exists). Never queries `headers_json` or `env_json` on `projection_mcp_servers`; redacts multiline PEM private keys and multiline logical/backslash/quoted/heredoc secrets (failing closed with `CompleteInventory = false` if redaction is ambiguous); degrades with `CompleteInventory = false` when `openbot.db` is missing or contains zero recognized `projection_*` tables.
- **Admin JSON & CLI parity (`mxtp agents`)**:
  - `mxtp agents list [--provider <kind>] [--json]` → `GET /api/admin/agents`
  - `mxtp agents show <slug> [--file <relpath>] [--json]` → `GET /api/admin/agents/{slug}`
  - `mxtp agents connect <slug> --provider <kind> [--display-name ...] [--machine ...] [--endpoint ...] [--secret-key ...] [--external-id ...] [--model ...] [--provider-name ...] [--poll-interval N] [--allow-tailnet] [--json]` → `POST /api/admin/agents`
  - `mxtp agents remove <slug> [--json]` → `DELETE /api/admin/agents/{slug}`
  - `mxtp agents sync [--slug <slug>] [--data-dir <dir>] [--workspace-dir <dir>] [--external-id <id>] [--sqlite3 <bin>] [--json]` (local paired-machine collector → `POST /api/agents/sync`, plus opt-in `[[agents]]` daemon polling in `client.toml`).
- **Read-only Core MCP tools (`/gateway/mixtape`, `/mcp`)**:
  - `list_agent_workspaces` (`provider` optional filter) — lists connected workspaces, counts, flags, and sync summaries without ever reading or returning keystore secret values.
  - `read_agent_workspace` (`slug`, optional `file`) — returns workspace config, indexed Markdown file inventory, sync state, and optional file contents (`workspace.toml` or any indexed workspace Markdown file).
  - Both tools are safe under OAuth 2.1 `mixtape:read` scope; Dreaming read paths observe workspaces read-only.

## How to get to it (user POV)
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
- `internal/core/agents/agents_test.go` — Pure config parsing/formatting, endpoint SSRF checks, Markdown layout validation, three-way reconciliation matrix, and conflict/secret refusal.
- `internal/store/workspaces_test.go` — Symlink-refused `LoadWorkspaces` walker, depth/budget caps, and case-insensitive `.md` indexing.
- `internal/agents/openbot_test.go` — OpenBot SQLite + workspace collector, multiline PEM & continued-secret redaction, `-wal`/`-shm`/`-journal` symlink/FIFO refusal, `immutable=1` guard, and partial-inventory safety.
- `internal/agents/state_store_test.go` — Atomic `0600` `<stateDir>/agents/<slug>.json` persistence and symlink refusal.
- `internal/hubapi/agents_test.go` — Admin CRUD, `/api/agents/sync` backup reconciliation, disallowed path `400` rejection, concurrent sync+delete `-race` safety, and OAuth 2.1 `mixtape:read` Core MCP verification.
- `internal/client/agents_test.go` — `client.toml` `[[agents]]` parsing/round-trip, duplicate-slug rejection, `mxtp agents` admin CLI, and local sync E2E.

## Gaps
- Hub Web UI pages for viewing and managing Agent Workspaces (Phase 2).
- Two-way push synchronization for external agent providers (Phase 2; Phase 1 is strictly backup-only).

## Gotchas
- `POST /api/agents/sync` accepts only Markdown files matching `store.LoadWorkspaces` (`*.md`, `memory/**/*.md`, `channels/**/*.md` within depth 4) and returns `400 Bad Request` for any non-Markdown, hidden dot-prefixed, or out-of-layout path.
- `secret_key` in `workspace.toml` names a keystore key only — never a raw credential — and neither `/api/admin/agents*` nor Core MCP tools ever read or return keystore secret values.
- `DELETE /api/admin/agents/{slug}` serializes with concurrent `POST /api/agents/sync` on the same slug and deletes `<stateDir>/agents/<slug>.json`; failed syncs never resurrect a deleted workspace's state file.
