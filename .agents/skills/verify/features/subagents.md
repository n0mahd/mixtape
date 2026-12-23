# Slash commands and subagents

## Routes
- `POST /settings/subagents`
- `GET /subagents`
- `GET /subagents/new`
- `POST /subagents/new`
- `GET /subagents/{name}`
- `GET /subagents/{name}/edit`
- `POST /subagents/{name}/edit`
- `POST /subagents/{name}/delete`
- `POST /import/subagent` (Import; with `theirs=1`, Take this machine's after Compare)
- `POST /import/subagents` (Import all clean new outside subagents and staged non-replacing remote proposals)
- `POST /import/subagent/keep` (Leave it outside, supporting local and machine-qualified remote keys)
- `GET /import/subagent/compare`
- `GET /api/admin/subagents` (CLI token: list stored subagents)
- `GET /api/admin/subagents/outside` (CLI token: list zero-secret hub-local outside subagents)
- `POST /api/admin/subagents/import` (CLI token: import clean local + staged remote outside subagents, supporting `name`, `machine`, `dry_run`)

## Sub-features
- Store: `<knowledge>/commands/<name>.md` and `<knowledge>/agents/<name>.md` in Claude
  Code's format (decisions 0028, 0078, 0079).
- Placement by mxtp (`internal/client/desired.go`, `internal/client/plan.go`, `internal/harness/`):
  - Slash commands: Claude Code (`~/.claude/commands`, shared by Grok Build), Grok Build
    (`~/.grok/commands` when Claude Code is off/absent), Pi (`~/.pi/agent/prompts`), and
    OpenCode (`~/.config/opencode/commands`, written directly as `0644`).
  - Subagents: Claude Code (`~/.claude/agents`, shared by Grok Build), Grok Build
    (`~/.grok/agents` when Claude Code is off/absent), OpenCode
    (`~/.config/opencode/agents`, rendered & written directly as `0644`), and Codex (`~/.codex/agents/<name>.toml`,
    rendered & written directly as `0644`). An existing non-symlink file at a rendered target is left alone as a conflict.
  - Both commands and subagents are read via `safefs.ReadBoundedRegular(..., 512*1024)` and parsed cleanly before placement.
- **Subagents**: an opt-in primary rail section (off by default in Settings → Subagents;
  visiting `/subagents` while off renders the off-state page with a Turn on button). When
  enabled it sits right after MCP wearing its indigo stripe (`#7C6CF0`) and adds a Home
  count tile right after MCP. Collapsible **In Mixtape** and **Outside Mixtape** sections:
  **In Mixtape** lists each definition with its description, or its problem with the red "!";
  **Pending subagent proposals** (`#subagent-proposals`) surfaces waiting `catalog.ProposalSubagent` proposals from paired machines with sanitized markdown preview, Import/Use this copy, and Decline;
  **Outside Mixtape** (`#outside`) lists regular subagent files across all subagent-capable harnesses (Claude Code `.md`, Codex `.toml`, OpenCode `.md`, Grok Build `.md`) on both the hub and paired remote machines (zero-secret `catalog.HarnessReport.SubagentsOutside`, capped at 50 per harness, zero `/machines` faults), with local 1-click **Import** (converting Codex `.toml` / OpenCode `.md` via `harness.ToStore`), **Compare** + **Take this machine's**, remote states (`new` with 1-click **Import** posting to `/proposals/{id}/approve`, `differs` linking **Review proposal** to `#subagent-proposals`, `pending` with collapsible `Stage now from CLI` → `mxtp subagents propose <name>`, `same` as `Also in Mixtape`, `blocked`), **Import all** (rendered when signed in with `> 1` distinct importable subagents), machine-qualified **Leave it outside** (`subagent:<machine>:<shown>`), and **Sign in to import** when signed out. Non-empty lists show a client-side live filter with Clear.
- **Cross-machine return & CLI (`mxtp subagents`)**: `internal/client/subagent_return.go` automatically queues up to 10 newly discovered secret-clean outside subagents per pass (including Codex `.toml`) as ledgered `catalog.ProposalSubagent` proposals (`subagents-returned.json`, `0600`, symlink-refused); `mxtp subagents list|outside|import|propose` provides full CLI parity.
- **Detail, New, Edit, Delete**: rendered sanitised prompt + facts panel; New creates a
  starter file; Edit provides **Edit / Preview** sanitized-Markdown tabs and checks frontmatter (`name` + `description`, <= 256 KB, UTF-8); every change is one Knowledge commit.
- **Built-in MCP subagent tools (`/gateway/mixtape`, `/mcp`)**: conditionally listed and callable **only while `Settings → Subagents` is on** (returns `"subagents off"` when off): `list_subagents`, `read_subagent`, `upsert_subagent` (enforces content scan + secret refusal + frontmatter), and `delete_subagent`, plus `mixtape_status` (`subagents_enabled`, `counts.subagents`) and `list_review_items` / `bring_in` for hub-local outside subagents (agents cannot approve `catalog.ProposalSubagent` proposals).

## How to get to it (user POV)
- Enable **Settings → Subagents** (or visit `/subagents` and press **Turn on Subagents**),
  then open rail **Subagents** (below **MCP**) or the Home **Subagents** tile → **New subagent**,
  a row, or an outside row's drawer.
- Built-in MCP: `list_subagents`, `read_subagent`, `upsert_subagent`, `delete_subagent`.
- Slash commands are placed on machines by `mxtp run` (no hub page yet).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id sub-check`) and `control-mixtape doctor --run-id sub-check` passed.

- **Inspect Subagents off-state and enable.** Run `control-mixtape browser --run-id sub-check goto /subagents`, `control-mixtape browser --run-id sub-check snapshot --aria --path subagents/off.aria.txt`, and `control-mixtape browser --run-id sub-check screenshot --path subagents/off-desktop.png --viewport desktop` (`horizontalOverflow: false`, `errors: []`). Click **Turn on Subagents** to enable the primary rail section and inspect collapsible **In Mixtape** / **Outside Mixtape** sections.

## Journeys
- `e2e/journeys/catalog/subagents.spec.mjs`: local Claude Code subagent list, live filter, create, view, edit + Preview tab, delete, local import, compare + take theirs, and local leave outside.
- `e2e/journeys/catalog/subagents-outside-import.spec.mjs`: T-108c Codex `.toml` + remote outside discovery, zero-secret `clients.json` / zero `/machines` faults, signed-out **Sign in to import**, `#subagent-proposals`, 1-click remote **Import**, **Import all**, and machine-qualified **Leave it outside**.
- Go tests: `internal/web/hooks_subagents_handlers_test.go`, `internal/hubapi/core_mcp_test.go`, `internal/hubapi/admin_parity_test.go`, `internal/store/parity_edge_cases_test.go`, `internal/harness/commands_test.go`, `internal/client/propose_and_cli_parity_test.go`, and `internal/client/e2e_sync_test.go`.

## Evidence
Screenshots of the list (In Mixtape, `#subagent-proposals`, `#outside`), a definition's page, New subagent, and the editor, light and dark, desktop and phone. Commits `"Create subagent <name> in Mixtape"`, `"Edit subagent …"`, `"Delete subagent …"`, `"Import subagents into Mixtape"` (web) / `"Bring <N> subagents into Mixtape"` (admin API), `"Leave subagent <label> outside Mixtape"`, and MCP `"Update subagent <slug>"`.

## Gaps
- No hub UI yet for slash commands (`commands/*.md`) or per-agent switches for commands/subagents.
- Known implementation gaps to track: `GET /api/admin/subagents/outside` currently ignores `?machine=` and returns hub-local items only; `planDefs` does not yet apply `[command.<name>]`/`[agent.<name>]` `off` overrides; `handleSubagentSave` does not yet enforce stale-save `409` checks on `base`.
- End-to-end journeys for rendered Codex/OpenCode subagents and Pi/OpenCode commands are
  not yet in `e2e/journeys/harnesses/`.

## Gotchas
- `handleSubagentsPage` uses `serveCachedPage` (5s HTML micro-cache) and `s.state.Snapshot()` for `[keep]` placements while reading subagent files directly inside the handler.
