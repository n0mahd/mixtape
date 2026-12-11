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
- `POST /import/subagent/keep` (Leave it outside)
- `GET /import/subagent/compare`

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
  visiting `/subagents` while off renders the off-state page with a Turn on button). When
  enabled it sits right after MCP wearing its indigo stripe (`#7C6CF0`) and adds a Home
  count tile right after MCP. Collapsible **In Mixtape** and **Outside Mixtape** sections:
  **In Mixtape** lists each definition with its description, or its problem with the red "!";
  **Outside Mixtape** lists regular `*.md` files in agents' folders on the hub's machine
  (New, Same, Differs, Blocked), with Import, Compare, and Leave it outside. Non-empty lists
  show a client-side live filter with Clear.
- **Detail, New, Edit, Delete**: rendered sanitised prompt + facts panel; New creates a
  starter file; Edit checks frontmatter (`name` + `description`, <= 256 KB, UTF-8) and
  refuses stale saves (409); every change is one Knowledge commit through `mixtape-web::change`.
- **Built-in MCP subagent tools (`/gateway/mixtape`, `/mcp`)**: exposes `list_subagents`,
  `read_subagent`, `upsert_subagent`, and `delete_subagent` with the same frontmatter,
  content-scanner, and secret-refusal checks as the web UI.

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
- `e2e/journeys/catalog/subagents.spec.mjs`: list, create, view, edit, delete, bring in, compare and take theirs, leave outside.
- Rust tests: `crates/mixtape-web/tests/suite/hooks_subagents.rs`, `crates/mixtape-client/tests/suite/commands.rs`, `crates/mixtape-client/tests/suite/run.rs`.

## Evidence
Screenshots of the list (both sections), a definition's page, New subagent and the editor,
light and dark, desktop and phone. Commits "Create subagent <name> in Mixtape", "Edit
subagent …", "Delete subagent …", "Bring subagent <name> into Mixtape from
~/.claude/agents/<file>", "Leave ~/.claude/agents/<file> outside Mixtape".

## Gaps
- No hub UI yet for slash commands (`commands/*.md`) or per-agent switches for commands/subagents.
- The check before sending does not yet list commands/subagents that can run something by
  itself (`Definition::runs_by_itself` is ready).
- Outside Mixtape reads only the hub's machine.
- End-to-end journeys for rendered Codex/OpenCode subagents and Pi/OpenCode commands are
  not yet in `e2e/journeys/harnesses/`.

## Gotchas
- `/subagents/new` shadows a definition named `new`, so New subagent refuses that name.
- The list reads the store directly (not the 3-second snapshot), so a change shows at once.
