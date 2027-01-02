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
- `GET /proposals`
- `GET /from-machines` (alias for `/proposals`)
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`

## Sub-features
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged
  hook (its `hook.toml` or script) shows the red `!` and a few words on its
  row in place of other flags, its lines first in the drawer, plus owner-only SHA-256-pinned
  **Dismiss** / **Restore** controls (`POST /flags/dismiss`, `POST /flags/restore` in
  `security.md`). Clean ones show nothing.
- **Pending hook proposals** (`#hook-proposals`, collapsible section with `(i)` info popover): staged hook proposals from agents (`propose_hook`),
  agent `bring_in` on outside hooks (stages a non-executable hook proposal for owner passkey
  review rather than committing directly; only agent approval is refused by `ApproveProposalWithMode`), and paired
  machines (`mxtp hooks propose`), rendered above **In Mixtape** when waiting.
  Uses shared `ui.ProjectHookProposals` (`internal/ui/projections.go`, `safefs.OpenRootNoSymlinkAncestors`) to classify New vs Edit against live `hooks/<slug>/hook.toml`, show description, scanner flags, provenance, full metadata (`event`, `matcher`, `run`, `timeout`, `harnesses`, `machines`), Myers context diffs (`diffContextLines=3`, `maxMyersEditDistance=512`, `maxDiffLinesPerFile=200`, bounded fallback; Desktop also caps `maxTotalDiffLines=400` / `maxPreviewLinesPerFile=120`), and full script + carried file contents. Malformed proposals (`Hook == nil`) render a blocked fallback (`Hook details could not be parsed.`) with Reject only. On Web Hub, signed-in owners' three actions — **Approve & Enable**, **Approve Paused** (both passkey-confirmed via `data-confirm="approve_proposal:<id>"` on `POST /proposals/{id}/approve` with `mode=enable|paused`), and **Reject** (`POST /proposals/{id}/decline`) — sit in `.drawer-head.proposal-actions` at the **top** of the drawer.
- **In Mixtape**: live text filter; clean summary rows show **only** `Name` + optional `Custom`/`Paused` badges (and risk/`Script missing`/problem flag when present — no summary explainer sentence and zero warning/status dots on clean rows across Web & Desktop), an inline **On / Off** toggle switch (when signed in; pauses by writing `enabled = false` to `hook.toml` and showing a muted **Paused** badge + drawer note without deleting the folder or script, omitting `enabled` when re-enabled; `mxtp hooks enable|disable` offers CLI parity and `mxtp` skips disabled hooks without reporting a fault), and a drawer holding description (`.drawer-desc`), `dl.facts` (`When`, `Scope`, `Tools`, `Runs`, `Agents`, `File`), carried script preview, and inline **Delete hook** confirmation (when signed in, removes the hook's folder in one commit and sends an update). Supports both **Standard** (single event) and **Custom (code)** (`mode = "custom"`, 1–5 multi-selected events passing `MIXTAPE_HOOK_EVENT`, `Custom` badge) hooks.
- **Outside Mixtape (`#outside`, T-108a universal parity)**:
  - **Hub-local outside hooks**: discovered across Claude Code (`~/.claude/settings.json`), Codex, Copilot CLI, Grok Build, and Antigravity. `~/.local/bin/*` is recognized as `PlaceOwner` (`HookOwnerUser`), not a tool. Tool-owned hooks (e.g. `~/.local/share/omarchy/*`, Herdr, Claude plugins, Codex system) render a calm neutral `.badge-muted` pill (`Added by <tool>`, zero red `.row-flag`), stay excluded from bulk **Import all** (`POST /import/hooks`) and auto-return, and allow explicit single-hook import (`POST /import/hook` with hidden `allow_tool=1`).
  - **Remote outside hooks**: populated from paired machines' sync reports (`report.harnesses[].hooks_outside`, excluding `[keep]` and already-replaced hooks). Signed out shows **Sign in to import** (`/signin?next=/hooks%23outside`). Signed in shows **Review proposal** (`#hook-proposals`) if a matching pending proposal exists; otherwise offers inline **Name** + **Only on `<machine>`** (checked by default) + passkey-confirmed **Import** (`POST /import/remote-hook`, `data-confirm="import_remote_hook"`, committing `hook.toml` + `0755` `run.sh`), plus **Leave it outside** (`POST /import/keep`). (Note: template slots for `Project`, `Flag`, `CleanupNotice`, and `ShortenedOrRedacted` exist in `outside_hooks.html` but are not currently populated by `hooks_handlers.go`.)
- **Hooks carry their scripts**: a drawer shows **Machines** ("<name> only") for a hook
  limited to machines and a red "!" with "Calls <path>, outside Mixtape" (`CallsOutside`) for a hook whose `run.sh` still calls a script in
  the home. Home's To Review offers **Import** (`aria-label="Import the script <name> calls"`, copying the script beside `run.sh` so it calls the copy; one commit), or **This machine only** when the
  script can't be brought in from the hub's machine. A healthy limit isn't listed there.
  Check before sending marks a new or changed hook whose script names paths outside its
  folder with the red "!" (`[data-outside]`), and each script a hook carries in its own
  folder with "Carries <file>. Read it for keys before sending." (`[data-carries]`).
  A `machines` limit naming no paired machine, or an empty one, shows as a problem on Home
  (`MixtapeHookRow.MachinesProblem` is not currently populated in the `/hooks` drawer); with the hub's machine not paired under the hub's name, Bring
  in and **This machine only** refuse to add a limit.
- Sections fold from their header and stay folded for the visit.
- **New hook** (signed in, the toolbar) and **Edit hook** (a Global hook's drawer): one form
  in sheets: optional collapsible **Import from JSON or command** panel on `/hooks/new`
  (`POST /hooks/new/import`, works with and without JS: pastes Claude Code, Codex,
  Antigravity JSON, Copilot CLI JSON, Gemini CLI JSON, or a raw shell command / `#!` script, hard-refuses secrets,
  surfaces content-scanner warnings in an Imported preview banner, auto-fills all form fields,
  and offers a 1-click **Load into form** list when a paste contains multiple hooks); name
  (new only), description; mode toggle (**Standard** single event vs **Custom (code)** 1–5 multi-selected events passing `MIXTAPE_HOOK_EVENT`); Tools shows only for Before a tool and After a tool; timeout in seconds (`store.MaxHookTimeout = 3600` on edit/import-snippet/save; `/hooks/new` currently displays `MaxTimeout: 300`); Agents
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
- Terminal: `mxtp hooks list|show|enable|disable|remove|import|propose` (`--allow-tool` supported on `import` and `propose`; `import --machine M` refuses and directs to `/hooks#outside` or `mxtp hooks propose` on `M`).

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id hooks-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id hooks-check` passed.

- **Inspect Hooks list and New hook form.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id hooks-check goto /hooks`, `.agents/skills/verify/bin/control-mixtape browser --run-id hooks-check snapshot --aria --path hooks/list.aria.txt`, `.agents/skills/verify/bin/control-mixtape browser --run-id hooks-check screenshot --path hooks/list-desktop.png --viewport desktop`, then `.agents/skills/verify/bin/control-mixtape browser --run-id hooks-check goto /hooks/new` and verify the **Import from JSON or command** panel and hook form render cleanly with zero console errors.

## Journeys
`e2e/journeys/catalog/hooks.spec.mjs`:
- hooks in Mixtape show their manifest; none outside
- Hooks and Memory sections fold on their own and stay folded (sessionStorage)
- a hand-made agent hook shows outside Mixtape
- signed out, a Mixtape hook has no Delete hook
- New hook (Preview, a key refused, Create) and Edit hook keeping the script's file name (stale edits, project scope 404 and signed-out/CSRF refusals are HTTP-tested in `internal/web/hooks_subagents_handlers_test.go` and `internal/web/custom_hooks_test.go`)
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
Screenshots of both sections and the open drawers; the title counts (`"<M> in Mixtape · <O> outside"`). Delete hook: one Knowledge commit "Delete hook no-rm in Mixtape"
removing `hooks/no-rm/hook.toml` and `check.sh`, the folder gone, Knowledge's remote at
that commit (sent), the flash "Removed from Mixtape…" and "0 in Mixtape". Go unit tests: `internal/ui/hook_diff_test.go`, `internal/web/hook_proposals_test.go`, `internal/webviews/hook_proposals_test.go`.

## Gaps
- **This machine only** from Home, the refused shapes (a missing file, a folder, a link,
  outside the home, unclear commands, other paths, a secret in the script, key files, files
  beside it) and limits holding no paired machine are driven in
  `internal/store/hook_files.go`, not in a browser journey.
- Project hooks (`.agents/hooks`) and the "Script missing" flag aren't driven (no seeded
  broken hook). **Import** and **Import all** are driven in
  `import.md`.
- What mxtp installs from a hook is the client area's journey.

## Gotchas
- A Mixtape hook's drawer holds the Delete hook `<summary>`: open the row with
  `:scope > summary`, not the first summary inside.
- The outside-hook journey writes `~/.claude/settings.json` in the hub's sandbox home and
  removes it; wait 3 s for the hub's cache either side.
