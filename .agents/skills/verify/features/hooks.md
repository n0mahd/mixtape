# Hooks

## Routes
- `GET /hooks`
- `GET /hooks/new`
- `POST /hooks/new`
- `POST /hooks/new/import` (Parse a pasted hook JSON or shell command into `/hooks/new`)
- `GET /hooks/{scope}/{name}/edit`
- `POST /hooks/{scope}/{name}/edit`
- `POST /hooks/{scope}/{name}/enabled`
- `POST /hooks/{scope}/{name}/delete`
- `POST /hooks/{scope}/{name}/script` (Home's **Import** (its script))
- `POST /hooks/{scope}/{name}/machine` (Home's **This machine only**)
- `POST /import/hook` (local outside hook import, incl. explicit `allow_tool=1`)
- `POST /import/remote-hook` (T-108a passkey-confirmed direct remote outside hook import)
- `POST /import/hooks` (bulk local clean outside hook import; excludes tool-owned)
- `POST /import/keep` (local & machine-qualified remote **Leave it outside**)
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`

## Sub-features
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged
  hook (its `hook.toml` or script) shows the red `!` and a few words on its
  row in place of other flags, its lines first in the drawer, plus owner-only SHA-256-pinned
  **Dismiss** / **Restore** controls (`POST /flags/dismiss`, `POST /flags/restore` in
  `security.md`). Clean ones show nothing.
- **Pending hook proposals** (`#hook-proposals`): staged hook proposals from agents (`propose_hook`),
  agent `bring_in` on outside hooks (stages a non-executable hook proposal for owner passkey
  review rather than committing directly; only approval is refused to agents/CLI), and paired
  machines (`hook_return` / `mxtp hooks propose`), rendered above **In Mixtape** when waiting.
  Shows New / Edit badge, description, scanner flags, provenance, full metadata (`event`,
  `matcher`, `run`, `timeout`, `harnesses`, `machines`), unified diff against the live hook
  for edits, and full script + carried file contents. Signed-in owners have three actions:
  **Approve & Enable** and **Approve Paused** (both passkey-confirmed via
  `data-confirm="approve_proposal:<id>"` on `POST /proposals/{id}/approve` with
  `mode=enable|paused`), and **Reject** (`POST /proposals/{id}/decline`). Approval by agents
  (`actor.IsAgent()`) is unconditionally refused (note: owner CLI tokens via `POST /api/admin/proposals/{id}/approve` are currently permitted to approve proposals).
- **Standard vs Custom (code-backed) hooks (T-145a/b)**:
  - **Standard** hooks bind a single `event` (plus optional `matcher` for tool events).
  - **Custom (code)** hooks (`mode = "custom"`, `events = [...]` with 1–5 events) let one script handle multiple lifecycle events; tool events are optional, `replaces` and non-tool `matcher` values are refused, and every harness writer injects `MIXTAPE_HOOK_EVENT=<event-id>` when dispatching each event (`internal/harness/hooks.go`, expanded by `internal/client/desired.go` with matcher gated strictly to tool events and deduplicated `HooksManaged` counts).
  - On `/hooks/new` and `/hooks/global/{name}/edit`, switching **Mode** to **Custom (code)** switches from single-event radios to 1–5 event checkboxes (`role="checkbox"`), hides the **Tools** matcher input whenever no tool event is checked (preserving it when a validation error exists), and swaps the untouched starter script to a `case "${MIXTAPE_HOOK_EVENT:-}"` template (`internal/webviews/static/mixtape.js`). On `/hooks` and `#hook-proposals`, custom hooks render a calm `.badge-muted` **Custom** badge and multi-event `When` label. `PUT /api/admin/hooks/{scope}/{name}` and `propose_hook` / `list_hooks` / `read_hook` support `mode`, `events`, and multi-file `files`.
- **In Mixtape**: live text filter, each `hooks/<name>/hook.toml` with description, event in words, **Custom** badge when `mode = "custom"`,
  "Script missing" flag, an inline **On / Off** toggle switch (when signed in; pauses by writing
  `enabled = false` to `hook.toml` and showing a muted **Paused** badge + drawer note without
  deleting the folder or script, and omits `enabled` when re-enabled; `mxtp hooks enable|disable`
  offers CLI parity and `mxtp` skips disabled hooks without reporting a fault), and a drawer
  with scope, tools (matcher), runs (script · timeout), carried script preview, agents, file,
  and inline **Delete hook** confirmation (when signed in, removes the hook's folder in one
  commit and sends an update).
- **Outside Mixtape (`#outside`, T-108a universal parity)**:
  - **Hub-local outside hooks**: discovered across Claude Code (`~/.claude/settings.json`), Codex, Copilot CLI, Grok Build, and Antigravity. `~/.local/bin/*` is recognized as `store.HookOwnerUser` (owner-owned), not a tool. Tool-owned hooks (e.g. `~/.local/share/omarchy/*`, Herdr, Claude plugins, Codex system) render a calm neutral `.badge-muted` pill (`Added by <tool>`, zero red `.row-flag`), stay excluded from bulk **Import all** (`POST /import/hooks`) and auto-return, and allow explicit single-hook import (`POST /import/hook` with hidden `allow_tool=1`). Project-repo hooks are blocked from global import.
  - **Remote outside hooks**: populated from paired machines' sync reports (`report.harnesses[].hooks_outside`, excluding `[keep]` and already-replaced hooks). Signed out shows **Sign in to import** (`/signin?next=/hooks%23outside`). Signed in shows **Review proposal** (`#hook-proposals`) if a matching pending proposal exists; if shortened (`…`) or redacted (`[redacted]`), directs to `mxtp hooks propose` or **New hook**; otherwise offers inline **Name** + **Only on `<machine>`** (checked by default) + passkey-confirmed **Import** (`POST /import/remote-hook`, `data-confirm="import_remote_hook"`, committing `hook.toml` + `0755` `run.sh`), plus **Leave it outside** (`POST /import/keep`).
- **Hooks carry their scripts**: a drawer shows **Machines** (`"All machines"` or comma-joined machine names on `/hooks`; `"<name> only"` on the edit form) for a hook
  limited to machines, and a red
  "!" with "Calls <path>, outside Mixtape" for a hook whose `run.sh` still calls a script in
  the home. Home's To Review offers **Import** (its script) for it (the script copied
  beside `run.sh`, which calls the copy; one commit), or **This machine only** when the
  script can't be brought in from the hub's machine. A healthy limit isn't listed there.
  Check before sending marks a new or changed hook whose script names paths outside its
  folder with the red "!" (`[data-outside]`), and each script a hook carries in its own
  folder with "Carries <file>. Read it for keys before sending." (`[data-carries]`).
  A `machines` limit naming no paired machine, or an empty one, shows as a problem on Home; with the hub's machine not paired under the hub's name, Bring
  in and **This machine only** refuse to add a limit.
- Both sections fold from their header and stay folded for the visit.
- **New hook** (signed in, the toolbar) and **Edit hook** (a Global hook's drawer): one form
  in sheets: optional collapsible **Import from JSON or command** panel on `/hooks/new`
  (`POST /hooks/new/import`, works with and without JS: pastes Claude Code, Codex,
  Copilot CLI, Antigravity JSON, or a raw shell command / `#!` script, hard-refuses secrets,
  surfaces content-scanner warnings in an Imported preview banner, auto-fills all form fields,
  and offers a 1-click **Load into form** list when a paste contains multiple hooks); name
  (new only), description; When it runs (a segmented control of the five
  events; Tools shows only for Before a tool and After a tool), timeout in seconds; Agents
  (Every agent, or Only with the agents Mixtape writes hooks for); the script (file name
  for a new hook, `run.sh` by default; text starting with `#!`, saved executable). An edit
  keeps the script's file name and the manifest's `replaces` and `machines` (shown, never
  typed), and adds an **Enabled on machines** toggle (`has_enabled=1`, `enabled=1`). **Preview** saves nothing: it shows the `hook.toml` that would be written and the
  secret check (the script detector Bring in uses, over the script and `hook.toml`), or
  each problem with the red "!". **Create**/**Save** refuses with the same reasons, a
  name already taken, a hook holding a link, or a change made meanwhile; otherwise one
  Knowledge commit ("Create hook <name> in Mixtape", "Edit hook <name> in Mixtape") synced automatically under Live background sync (decision 0108, no per-save Check before sending stop; manual Send still shows Check before sending `[data-carries]`/`[data-outside]`). Project
  hooks have no Edit button; `/hooks/<project>/<name>/edit` is a 404.

## How to get to it (user POV)
- Rail **Hooks** → filter / expand a row → carried script preview, **On / Off** toggle, **Edit hook**, or **Delete hook** → **Delete** (signed in).
- Rail **Hooks** → **New hook** (with optional **Import from JSON or command** panel).
- Terminal: `mxtp hooks list|show|enable|disable|remove|import|propose` (`--allow-tool` supported on `import` and `propose`).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id hooks-check`) and `control-mixtape doctor --run-id hooks-check` passed.

- **Inspect Hooks list and create a Custom (code-backed) hook.** Run `control-mixtape browser --run-id hooks-check goto /hooks/new`, switch mode with `click --label "Custom (code)"`, fill `Name` and `Description`, check events using `--role checkbox --name "Session start"` and `--role checkbox --name "Agent stops"` (use `--role checkbox` because Standard-mode event radios stay in the DOM), click `Preview` (`--exact`) to confirm `mode = "custom"` and `MIXTAPE_HOOK_EVENT` starter script, then click `Create` (`--exact --wait-nav`), verify `hooks/<name>/hook.toml` + `run.sh` in `git --run-id hooks-check knowledge -- log -1 --stat`, and capture `/hooks` ARIA + desktop screenshot confirming the `.badge-muted` **Custom** pill and zero console errors.

## Journeys
`e2e/journeys/catalog/hooks.spec.mjs`:
- hooks in Mixtape show their manifest; none outside
- Hooks and Memory sections fold on their own and stay folded (sessionStorage)
- a hand-made agent hook shows outside Mixtape
- signed out, a Mixtape hook has no Delete hook
- New hook (Preview, a key refused, Create) and Edit hook keeping the script's file name (stale edits, project scope 404 and signed-out/CSRF refusals are HTTP-tested in `internal/web/hooks_subagents_handlers_test.go`, `internal/web/hook_proposals_test.go`, and `internal/web/custom_hooks_test.go`; core/client/MCP custom-hook tests live in `internal/store/hook_files_test.go`, `internal/harness/hooks_test.go`, `internal/client/custom_hooks_test.go`, and `internal/hubapi/custom_hooks_test.go`)
- Delete hook in its drawer removes it from Mixtape in one commit (synced automatically under Live background sync, decision 0108)

`e2e/journeys/catalog/hooks-outside-import.spec.mjs`:
- T-108a remote `~/.local/bin` owner hook recognition, calm `.badge-muted` tool-owned pills (zero red `.row-flag`), signed-out **Sign in to import**, **Review proposal**, passkey-confirmed `POST /import/remote-hook` with **Only on `<machine>`** checked/unchecked, remote **Leave it outside**, and local tool-owned `allow_tool=1` import

`e2e/journeys/catalog/hook-scripts.spec.mjs`:
- a hook brought in before is skipped by mxtp where its script is missing ("hook legacy skipped here: … is not on this machine"), and repaired from Home with **Import** (its script); background sync sends the repair with no tap and the paired machine then runs it
- bringing in a hook that calls a script carries it, background sync sends it with no tap (decision 0108), and a paired machine without the script runs the hook (`[data-carries]` / `[data-outside]` on manual Check before sending are unit-tested in `internal/hubapi/`)

`e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` (two paired machines with
Claude Code, Codex and Antigravity):
- New hook refuses a script holding a key in place (nothing committed or written), then a
  clean hook is created and synced via background sync with no tap, and mxtp writes it into Claude Code, Codex and
  Antigravity with its matcher and timeout
- Edit hook changes its tools (`Bash|Edit`) and script; the next update rewrites every
  agent's entry on both machines
- a hook wrapping `~/.claude/hooks/guard.py`, which only workstation has: installed there,
  skipped on laptop (a line in `mxtp run`, never a red line on Machines: decision
  0089); once the script is deleted from workstation
  the next run takes the managed entry out of every agent's settings there
- (`multi-machine-day.spec.mjs` also confirms a new hook with its script syncs under Live background sync with zero passkey taps)

## Evidence
Screenshots of both sections and the open drawers; the title counts
(`"N in Mixtape · M outside"` — pending proposals render in `#hook-proposals` above **In Mixtape** without adding a third count segment to the header). Delete hook: one Knowledge commit "Delete hook no-rm in Mixtape"
removing `hooks/no-rm/hook.toml` and `check.sh`, the folder gone, Knowledge's remote at
that commit (sent), the flash "Removed from Mixtape…" and "0 in Mixtape".

## Gaps
- Custom (code-backed) hooks (`T-145a/b`) are covered by Go unit/integration tests (`internal/store/hook_files_test.go`, `internal/harness/hooks_test.go`, `internal/client/custom_hooks_test.go`, `internal/hubapi/custom_hooks_test.go`, `internal/web/custom_hooks_test.go`) and interactive `control-mixtape` driving, but do not yet have a dedicated Playwright E2E spec.
- **This machine only** from Home, the refused shapes (a missing file, a folder, a link,
  outside the home, unclear commands, other paths, a secret in the script, key files, files
  beside it) and limits holding no paired machine are driven in
  `internal/store/hook_files_test.go`, not in a browser journey.
- Project hooks (`.agents/hooks`) and the "Script missing" flag aren't driven (no seeded
  broken hook). **Import** and **Import all** are driven in
  `import.md`.
- What mxtp installs from a hook is the client area's journey.

## Gotchas
- On `/hooks/new` and `/hooks/global/{name}/edit`, Standard-mode event `<input type="radio" name="event">` elements remain in the DOM when **Custom (code)** mode is selected; target Custom-mode event checkboxes with `--role checkbox --name "<Event>"` (never `--label` alone).
- A Mixtape hook's drawer holds the Delete hook `<summary>`: open the row with
  `:scope > summary`, not the first summary inside.
- The outside-hook journey writes `~/.claude/settings.json` in the hub's sandbox home and
  removes it; wait 3 s for the hub's cache either side.
