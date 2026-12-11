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
  or CLI tokens (`mxtp proposals approve`) is unconditionally refused.
- **In Mixtape**: live text filter, each `hooks/<name>/hook.toml` with description, event in words,
  "Script missing" flag, an inline **On / Off** toggle switch (when signed in; pauses by writing
  `enabled = false` to `hook.toml` and showing a muted **Paused** badge + drawer note without
  deleting the folder or script, and omits `enabled` when re-enabled; `mxtp hooks enable|disable`
  offers CLI parity and `mxtp` skips disabled hooks without reporting a fault), and a drawer
  with scope, tools (matcher), runs (script · timeout), carried script preview, agents, file,
  and inline **Delete hook** confirmation (when signed in, removes the hook's folder in one
  commit and sends an update).
- **Outside Mixtape**: hooks found in agents' own configs on the hub machine (e.g. Claude
  Code's `~/.claude/settings.json`, Codex, Gemini CLI, Copilot CLI, Antigravity) AND
  cross-machine outside hooks reported by paired machines via `hook_return` (surfaced with
  source machine provenance and `Manual cleanup` guidance when outside the hub), with the
  agent's mark, command, event · matcher, config path and timeout; "No agent on this
  machine has hooks of its own." when none.
- **Hooks carry their scripts**: a drawer shows **Machines** ("<name> only") for a hook
  limited to machines, **Also names** for other local paths its command names, and a red
  "!" with "Calls <path>, outside Mixtape" for a hook whose `run.sh` still calls a script in
  the home. Home's To Review offers **Import** (its script) for it (the script copied
  beside `run.sh`, which calls the copy; one commit), or **This machine only** when the
  script can't be brought in from the hub's machine. A healthy limit isn't listed there.
  Check before sending marks a new or changed hook whose script names paths outside its
  folder with the red "!" (`[data-outside]`), and each script a hook carries in its own
  folder with "Carries <file>. Read it for keys before sending." (`[data-carries]`).
  A `machines` limit naming no paired machine, or an empty one, shows as a problem on Home
  and in the hook's drawer; with the hub's machine not paired under the hub's name, Bring
  in and **This machine only** refuse to add a limit.
- Both sections fold from their header and stay folded for the visit.
- **New hook** (signed in, the toolbar) and **Edit hook** (a Global hook's drawer): one form
  in sheets: optional collapsible **Import from JSON or command** panel on `/hooks/new`
  (`POST /hooks/new/import`, works with and without JS: pastes Claude Code, Codex, Gemini CLI,
  Copilot CLI, Antigravity JSON, or a raw shell command / `#!` script, hard-refuses secrets,
  surfaces content-scanner warnings in an Imported preview banner, auto-fills all form fields,
  and offers a 1-click **Load into form** list when a paste contains multiple hooks); name
  (new only), description; When it runs (a segmented control of the five
  events; Tools shows only for Before a tool and After a tool), timeout in seconds; Agents
  (Every agent, or Only with the agents Mixtape writes hooks for); the script (file name
  for a new hook, `run.sh` by default; text starting with `#!`, saved executable). An edit
  keeps the script's file name and the manifest's `replaces` and `machines` (shown, never
  typed). **Preview** saves nothing: it shows the `hook.toml` that would be written and the
  secret check (the script detector Bring in uses, over the script and `hook.toml`), or
  each problem with the red "!". **Create**/**Save** refuses with the same reasons, a
  name already taken, a hook holding a link, or a change made meanwhile; otherwise one
  Knowledge commit ("Create hook <name> in Mixtape", "Edit hook <name> in Mixtape") and,
  with Save sends on, an update in the same tap through Check before sending. Project
  hooks have no Edit button; `/hooks/<project>/<name>/edit` is a 404.

## How to get to it (user POV)
- Rail **Hooks** → filter / expand a row → carried script preview, **On / Off** toggle, **Edit hook**, or **Delete hook** → **Delete** (signed in).
- Rail **Hooks** → **New hook** (with optional **Import from JSON or command** panel).
- Terminal: `mxtp hooks list|show|add|edit|enable|disable|delete|propose`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id hooks-check`) and `control-mixtape doctor --run-id hooks-check` passed.

- **Inspect Hooks list and New hook form.** Run `control-mixtape browser --run-id hooks-check goto /hooks`, `control-mixtape browser --run-id hooks-check snapshot --aria --path hooks/list.aria.txt`, `control-mixtape browser --run-id hooks-check screenshot --path hooks/list-desktop.png --viewport desktop`, then `control-mixtape browser --run-id hooks-check goto /hooks/new` and verify the **Import from JSON or command** panel and hook form render cleanly with zero console errors.

## Journeys
`e2e/journeys/catalog/hooks.spec.mjs`:
- hooks in Mixtape show their manifest; none outside
- Hooks and Memory sections fold on their own and stay folded (sessionStorage)
- a hand-made agent hook shows outside Mixtape
- signed out, a Mixtape hook has no Delete hook
- New hook (Preview, a key refused, Create) and Edit hook keeping the script's file name (stale edits, project scope 404 and signed-out/CSRF refusals are HTTP-tested in `crates/mixtape-web/tests/suite/hooks_subagents.rs`)
- Delete hook in its drawer removes it from Mixtape in one commit (through Check before sending, as every hook change)

`e2e/journeys/catalog/hook-scripts.spec.mjs`:
- a hook brought in before is flagged on Check before sending, skipped by mxtp where its
  script is missing ("hook legacy skipped here: … is not on this machine"), and repaired
  from Home with **Import** (its script); the paired machine then runs it
- bringing in a hook that calls a script carries it, Check before sending shows the copy,
  and a paired machine without the script runs the hook

`e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` (two paired machines with
Claude Code, Codex and Gemini CLI):
- New hook refuses a script holding a key in place (nothing committed or written), then a
  clean hook is created with one tap and mxtp writes it into Claude Code, Codex and
  Gemini CLI with its matcher and timeout
- Edit hook changes its tools (`Bash|Edit`) and script; the next update rewrites every
  agent's entry on both machines
- a hook wrapping `~/.claude/hooks/guard.py`, which only workstation has: installed there,
  skipped on laptop (a line in `mxtp run`, never a red line on Machines: decision
  0089); once the script is deleted from workstation
  the next run takes the managed entry out of every agent's settings there
- (New hook while sync is Live still asks for the passkey and shows Check
  before sending: `multi-machine-day.spec.mjs`)

## Evidence
Screenshots of both sections and the open drawers; the title counts
("1 in Mixtape · 1 outside"). Delete hook: one Knowledge commit "Delete hook no-rm in Mixtape"
removing `hooks/no-rm/hook.toml` and `check.sh`, the folder gone, Knowledge's remote at
that commit (sent), the flash "Removed from Mixtape…" and "0 in Mixtape".

## Gaps
- **This machine only** from Home, the refused shapes (a missing file, a folder, a link,
  outside the home, unclear commands, other paths, a secret in the script, key files, files
  beside it) and limits holding no paired machine are driven in
  `crates/mixtape-web/tests/suite/hook_scripts.rs`, not in a browser journey.
- Project hooks (`.agents/hooks`) and the "Script missing" flag aren't driven (no seeded
  broken hook). **Import** and **Import all** are driven in
  `import.md`.
- What mxtp installs from a hook is the client area's journey.

## Gotchas
- A Mixtape hook's drawer holds the Delete hook `<summary>`: open the row with
  `:scope > summary`, not the first summary inside.
- The outside-hook journey writes `~/.claude/settings.json` in the hub's sandbox home and
  removes it; wait 3 s for the hub's cache either side.
