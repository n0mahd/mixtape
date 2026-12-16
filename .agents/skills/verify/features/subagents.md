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
- `GET /api/admin/subagents/outside` (CLI token: list zero-secret local + remote outside subagents, optional `?machine=M`)
- `POST /api/admin/subagents/import` (CLI token: import clean local + staged remote outside subagents, supporting `name`, `machine`, `dry_run`)

## Sub-features
- Store: `<knowledge>/commands/<name>.md` and `<knowledge>/agents/<name>.md` in Claude
  Code's format (decisions 0028, 0078, 0079).
- Placement by mxtp (`crates/mixtape-client/src/defs.rs`, `crates/mixtape-harness/src/commands.rs`):
  - Slash commands: Claude Code (`~/.claude/commands`, shared by Grok Build), Grok Build
    (`~/.grok/commands` when Claude Code is off/absent), Pi (`~/.pi/agent/prompts`), and
    OpenCode (`~/.config/opencode/commands`, rendered into
    `~/.local/share/mixtape/sources/rendered/opencode/commands/` read-only and linked).
  - Subagents: Claude Code (`~/.claude/agents`, shared by Grok Build), Grok Build
    (`~/.grok/agents` when Claude Code is off/absent), OpenCode
    (`~/.config/opencode/agents`, rendered), and Codex (`~/.codex/agents/<name>.toml`,
    rendered). An own file that holds Mixtape's exact bytes becomes the link (`FileToLink`
    without a copy); one that differs stays and is reported.
  - Per-agent `off` exceptions live in `[command.<name>]` and `[agent.<name>]` in
    `mixtape/placements.toml`. Definitions that set keys another agent cannot carry over
    (e.g. `tools`, `permissionMode`, `hooks`, `context: fork`) are skipped for that agent
    and reported.
  - Both commands and subagents must pass `installable_text` (<= 256 KiB, UTF-8, no
    external symlink), match the pinned bytes in the signed commit, and parse.
- **Subagents**: an opt-in primary rail section (off by default in Settings → Subagents;
  visiting `/subagents` while off renders the off-state page with **Turn on Subagents** when signed in, or a **Sign in** link `/signin?next=/subagents` when signed out). When
  enabled it sits right after MCP wearing its indigo stripe (`#7C6CF0`) and adds a Home
  count tile right after MCP. Collapsible **In Mixtape** and **Outside Mixtape** sections:
  **In Mixtape** lists each definition with its description, or its problem with the red "!";
  **Pending subagent proposals** (`#subagent-proposals`) surfaces waiting `Kind::Subagent` proposals from paired machines with sanitized markdown preview, Import/Use this copy (`aria-label="Import/Use this copy of <title> from <machine>"`), and Decline (`aria-label="Decline <title> from <machine>"`);
  **Outside Mixtape** (`#outside`) lists regular subagent files across all subagent-capable harnesses (Claude Code `.md`, Codex `.toml`, OpenCode `.md`, Grok Build `.md`) on both the hub and paired remote machines (zero-secret `HarnessReport::subagents_outside`, capped at 50 per harness, zero `/machines` faults), with local 1-click **Import** (`aria-label="Import <name>"`, converting Codex `.toml` / OpenCode `.md` via `commands::to_store`), **Compare** + **Take this machine's**, local `same` showing badge `Same` without **Leave it outside**, remote states (`new` with 1-click **Import** `aria-label="Import <name> from <machine>"` posting to `/proposals/{id}/approve`, `differs` linking **Review proposal** to `#subagent-proposals`, `pending` with collapsible `Stage now from CLI` → `mxtp subagents propose <name>`, `same` as `Also in Mixtape` WITH **Leave it outside**, `blocked`), **Import all** (`aria-label="Import all subagents"`, rendered when signed in with `> 1` distinct importable subagents), machine-qualified **Leave it outside** (`subagent:<machine_lower>:<shown>`, lowercasing the machine name and also declining matching waiting proposals), and **Sign in to import** when signed out (on `new`/`differs` rows and `#subagent-proposals`). Non-empty lists show a client-side live filter with Clear.
- **Cross-machine return & CLI (`mxtp subagents`)**: `mixtape-client::subagent_return` automatically queues up to 10 newly discovered secret-clean outside subagents per pass (including Codex `.toml`) as ledgered `Kind::Subagent` proposals (`subagents-returned.json`, `0600`, symlink-refused); `mxtp subagents [list] [--json] | outside [--machine M] [--json] | import [name|--all] [--machine M] [--dry-run] [--json] | propose [key|name|--all] [--dry-run] [--json]` provides full CLI parity (`import` with no target lists outside subagents; `propose` runs locally against `client.toml` and preserves full `Report` via `pass::snapshot_report`).
- **Detail, New, Edit, Delete**: rendered sanitised prompt + facts panel; New creates a
  starter file; Edit provides **Edit / Preview** sanitized-Markdown tabs, checks frontmatter (`name` + `description`, <= 256 KB, UTF-8), and
  refuses stale saves (409); every change is one Knowledge commit through `mixtape-web::change`.
- **Built-in MCP subagent tools (`/gateway/mixtape`, `/mcp`)**: conditionally listed and callable **only while `Settings → Subagents` is on** (when off, JSON-RPC returns `"Subagents is off on this hub; the owner can turn it on in Settings."`, logs `"subagents off"`, and `mixtape_status` zeroes `counts.subagents` to `0`): `list_subagents`, `read_subagent`, `upsert_subagent` (write-gated by `can_write`, enforces `agent_scan` + `check_no_secrets` + frontmatter), and `delete_subagent` (write-gated by `can_write`, commits `"Delete subagent <name> in Mixtape"`), plus `mixtape_status` (`subagents_enabled`, `counts.subagents`). Separately, `list_review_items` and `bring_in` discover and import clean hub-local `State::New` outside subagents (enforcing `flag_in` content scanning) regardless of the `Settings → Subagents` toggle (agents cannot approve `Kind::Subagent` proposals). Note `GET`/`PATCH /api/admin/settings` also reads/toggles `subagents: bool` (not yet exposed as a `mxtp settings` CLI flag).

## How to get to it (user POV)
- Enable **Settings → Subagents** (or visit `/subagents` and press **Turn on Subagents**),
  then open rail **Subagents** (below **MCP**) or the Home **Subagents** tile → **New subagent**,
  a row, or an outside row's drawer.
- Built-in MCP: `list_subagents`, `read_subagent`, `upsert_subagent`, `delete_subagent`.
- Slash commands are placed on machines by `mxtp run` (no hub page yet).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id sub-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id sub-check` passed.

- **Inspect Subagents off-state and enable.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id sub-check goto /subagents`, `.agents/skills/verify/bin/control-mixtape browser --run-id sub-check snapshot --aria --path subagents/off.aria.txt`, and `.agents/skills/verify/bin/control-mixtape browser --run-id sub-check screenshot --path subagents/off-desktop.png --viewport desktop --theme light` (`horizontalOverflow: false`, `errors: []`). Click **Turn on Subagents** (`--wait-nav`) to enable the primary rail section and inspect collapsible **In Mixtape** / **Outside Mixtape** sections.

## Journeys
- `e2e/journeys/catalog/subagents.spec.mjs`: local Claude Code subagent list, live filter, create, view, edit + Preview tab, delete, local import, compare + take theirs, and local leave outside.
- `e2e/journeys/catalog/subagents-outside-import.spec.mjs`: T-108c Codex `.toml` + remote outside discovery, zero-secret `clients.json` / zero `/machines` faults, signed-out **Sign in to import**, `#subagent-proposals`, 1-click remote **Import**, **Import all**, and machine-qualified **Leave it outside**.
- Rust tests: `crates/mixtape-web/tests/suite/hooks_subagents.rs`, `crates/mixtape-web/tests/suite/core_mcp.rs`, `crates/mixtape-web/src/subagent_ops.rs`, `crates/mixtape-web/src/admin_api.rs`, `crates/mixtape-fs/src/subagents.rs`, `crates/mixtape-client/src/subagent_return.rs`, `crates/mixtape-client/src/cli/mod.rs`, `crates/mixtape-client/tests/suite/commands.rs`, `crates/mixtape-client/tests/suite/run.rs`.

## Evidence
Screenshots of the list (In Mixtape, `#subagent-proposals`, `#outside`), a definition's page, New subagent, and the editor, light and dark, desktop and phone. Commits `"Create subagent <name> in Mixtape"`, `"Edit subagent …"`, `"Delete subagent …"`, `"Bring subagent <name> into Mixtape from <shown>"`, `"Bring subagent <name> in from <machine>"`, `"Take <shown>'s copy of subagent <name> into Mixtape"`, `"Bring <N> subagents into Mixtape"`, `"Leave <shown> [on <machine>] outside Mixtape"`, and MCP `"Create/Update subagent <name> via MCP"`.

## Gaps
- No hub UI yet for slash commands (`commands/*.md`) or per-agent switches for commands/subagents.
- The check before sending does not yet list commands/subagents via `Definition::runs_by_itself` (frontmatter `hooks:` inside `agents/<name>.md` are already surfaced on the check page).
- End-to-end journeys for rendered Codex/OpenCode subagents and Pi/OpenCode commands are
  not yet in `e2e/journeys/harnesses/`.

## Gotchas
- `/subagents/new` shadows a definition named `new`: `POST /subagents/new` refuses `"new"`, whereas `subagents::check`, outside import, and MCP `upsert_subagent` do not yet reject `"new"` (product gap: an imported `agents/new.md` is shadowed by `/subagents/new`).
- Known stale template copy: `templates/subagent.html` still hardcodes `Agents: Claude Code` / `Links: ~/.claude/agents/<name>.md`, `templates/subagent_new.html` mentions `Claude Code` only, and `templates/subagents_off.html` / `templates/settings.html` mention `Claude Code and Codex` only (omitting OpenCode and Grok Build).
- The list reads the store directly (not the 3-second snapshot), so a change shows at once.
- Only `GET /subagents` gates on `Settings → Subagents`; direct routes (`/subagents/new`, `/subagents/{name}`, `/subagents/{name}/edit`, `/subagents/{name}/delete`, `/import/subagent*`, and `/api/admin/subagents*`) do not gate on `enabled(&s)`.
