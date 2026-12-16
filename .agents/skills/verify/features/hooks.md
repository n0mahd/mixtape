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
- `POST /import/keep` (local & remote **Leave it outside** using plain `hook:<config>#<fingerprint>` keys)
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`
- `GET /api/admin/hooks`
- `POST /api/admin/hooks/import`
- `GET /api/admin/hooks/{scope}/{name}`
- `PUT /api/admin/hooks/{scope}/{name}`
- `DELETE /api/admin/hooks/{scope}/{name}`
- `POST /api/admin/hooks/{scope}/{name}/enabled`
- `POST /api/admin/proposals/{id}/approve`
- `POST /api/admin/proposals/{id}/decline`

## Sub-features
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged
  hook (its `hook.toml` or script) shows the red `!` and a few words on its
  row in place of other flags, its lines first in the drawer, plus owner-only SHA-256-pinned
  **Dismiss alert** / **Restore alert** controls (`POST /flags/dismiss`, `POST /flags/restore` in
  `security.md`). Clean ones show nothing.
- **Pending hook proposals** (`#hook-proposals`): staged hook proposals from agents (`propose_hook`),
  agent `bring_in` on outside hooks (`hook:*`) and hook script repairs (`hook-script:*`, both script-copy and machine-only edits — staging a non-executable hook proposal for owner passkey
  review rather than committing directly; only approval is refused to agents/CLI), and paired
  machines (`hook_return` / `mxtp hooks propose`), rendered above **In Mixtape** when waiting.
  Shows New / Edit badge, description, scanner flags, provenance, full metadata (`event`,
  `matcher`, `run`, `timeout`, `harnesses`, `machines`), unified diff against the live hook
  for edits, and full script + carried file contents. Signed-in owners have three actions:
  **Approve & Enable** and **Approve Paused** (both passkey-confirmed via
  `data-confirm="approve_proposal:<id>"` on `POST /proposals/{id}/approve` with
  `mode=enable|paused`), and **Reject** (`POST /proposals/{id}/decline`). Approval by agents
  or CLI tokens (`mxtp proposals approve`) is unconditionally refused.
- **In Mixtape**: live text filter, listing both Global (`hooks/<name>/hook.toml`) and project (`.agents/hooks/<name>/hook.toml`) hooks. Collapsed rows show only the name, optional muted **Paused** badge, risk/"Script missing"/problem indicator, and (outside `<details class="row">`, when signed in) an inline `role="switch"` (`aria-label="Enable hook <name>"`; pauses by writing `enabled = false` to `hook.toml` without deleting the folder or script, omits `enabled` when re-enabled, and works for both Global and project hooks; `mxtp hooks enable|disable` offers CLI parity and `mxtp` skips disabled hooks without reporting a fault). Expanding a row opens `.drawer` with description, **When** (event in words), scope, tools (matcher), runs (script · timeout), carried script preview, agents, file, **Edit hook** (Global hooks only), and inline **Delete hook** confirmation (signed in, Global or project; removes the hook's folder in one commit and sends an update).
- **Outside Mixtape (`#outside`, T-108a universal parity)**:
  - **Hub-local outside hooks**: discovered across Claude Code (`~/.claude/settings.json` and `~/.claude/settings.local.json`), Codex, Gemini CLI, Copilot CLI, Grok Build, Muse (read-only/hard-blocked), Antigravity (standalone `~/.gemini/config/hooks.json` plus up to 32 symlink-free T3 Code isolated profiles `~/.t3/userdata/providers/antigravity/<64-hex>/config/hooks.json`, skipping symlinks to global; reconciled with mode `0600` and deduplicated in `report.rs` per T-113, tested in `crates/mixtape-client/tests/suite/t3_antigravity.rs`), and registered project repos' `.claude/settings{.local,}.json` + `.codex/hooks.json`. `~/.local/bin/*` is recognized as `Place::Owner` (`HookOwner::Owner`), not a tool. Tool-owned hooks (e.g. `~/.local/share/omarchy/*`, Herdr, Claude plugins, Codex system) render a calm neutral `.badge-muted` pill (`Added by <tool>`, zero red `.row-flag`), stay excluded from bulk **Import all** (`POST /import/hooks`, rendered when `outside.importable > 1`) and auto-return, and allow explicit single-hook import (`POST /import/hook` with hidden `allow_tool=1`); signed-out local importable hooks show **Sign in to import** (`/signin?next=/hooks%23outside`). Grok, Copilot, and non-default Claude/Codex configs show post-import **Manual cleanup** notices; project-repo hooks show a project scope badge and are hard-blocked (`importable = false`, so they do not render the importable Manual cleanup notice).
  - **Remote outside hooks**: populated from paired machines' sync reports (`report.harnesses[].hooks_outside`, excluding `[keep]` and already-replaced hooks). Signed out shows **Sign in to import** (`/signin?next=/hooks%23outside`). Signed in shows **Review proposal** (`#hook-proposals`) if a matching pending proposal exists; if shortened (`…`) or redacted (`••••`), directs to `mxtp hooks propose` or **New hook**; otherwise offers inline **Name** + **Only on `<machine>`** (checked by default) + passkey-confirmed **Import** (`POST /import/remote-hook`, `data-confirm="import_remote_hook"`, committing `hook.toml` + `0755` `run.sh`), plus **Leave it outside** (`POST /import/keep`).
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
- All three sections (`#hook-proposals`, **In Mixtape**, and **Outside Mixtape**) fold from their header and stay folded for the visit.
- **New hook** (signed in, the toolbar) and **Edit hook** (a Global hook's drawer): one form
  in sheets: optional collapsible **Import from JSON or command** panel on `/hooks/new`
  (`POST /hooks/new/import`, textarea `JSON or shell command` + **Parse & fill form**, works with and without JS: pastes Claude Code, Codex, Gemini CLI,
  Copilot CLI, Antigravity JSON, or a raw shell command / `#!` script — note the UI hint/error copy in `hook_form.html` omits Copilot CLI even though the parser supports it — hard-refuses secrets,
  surfaces content-scanner warnings in an Imported preview banner, auto-fills all form fields,
  and offers a 1-click **Load into form** list when a paste contains multiple hooks); name
  (new only), description; When it runs (a segmented control of the five
  events; Tools shows only for Before a tool and After a tool), timeout in seconds; Agents
  (Every agent, or Only with the hook-config harnesses — note `hook_harnesses()` currently includes Muse alongside the 6 hook-writing harnesses even though `mxtp` skips Muse); the script (**File** `run.sh` and **Text** on new; sr-only **Script text** on edit; starts with `#!`, saved executable). An edit
  keeps the script's file name and the manifest's `replaces` and `machines` (shown, never
  typed), and adds an **Enabled on machines** toggle (`has_enabled=1`, `enabled=1`). **Preview** saves nothing: it shows the `hook.toml` that would be written and the
  secret check (the script detector Bring in uses, over the script and `hook.toml`), or
  each problem with the red "!". **Create**/**Save** refuses with the same reasons, a
  name already taken, a hook holding a link, or a change made meanwhile; otherwise one
  Knowledge commit ("Create hook <name> in Mixtape", "Edit hook <name> in Mixtape") synced automatically under Live background sync (decision 0108, no per-save Check before sending stop; manual Send still shows Check before sending `[data-carries]`/`[data-outside]`). Project
  hooks have no Edit button; `/hooks/<project>/<name>/edit` is a 404.

## How to get to it (user POV)
- Rail **Hooks** → filter / inline `Enable hook <name>` row switch, or expand a row → carried script preview, **Edit hook** (Global), or **Delete hook** → **Delete** (signed in); `#hook-proposals` (also mirrored on `/proposals`) and Home's To review (for one-time script repairs).
- Rail **Hooks** → **New hook** (with optional **Import from JSON or command** panel).
- Terminal: `mxtp hooks list [--json] | show <name> [--project P] [--json] | enable|disable|remove <name> [--project P] [--json] | import [key|--all] [--allow-tool] [--dry-run] [--json] | propose [key|name|--all] [--allow-tool] [--dry-run] [--json]` (`import --machine M` refuses and directs to `/hooks#outside` or `mxtp hooks propose` on `M`; note `PUT /api/admin/hooks/{scope}/{name}` is Admin API only with no `mxtp hooks` subcommand).
- Built-in MCP: `list_hooks`, `read_hook`, `propose_hook`, `list_review_items`, `bring_in` (`hook:*`, `hook-script:*`), and `list_proposals`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id hooks-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id hooks-check` passed.

- **Inspect Hooks list, inline pause/enable, and New hook snippet import.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id hooks-check goto /hooks`, `snapshot --path hooks/list.aria.txt`, `screenshot --path hooks/list-desktop-light.png --viewport desktop --theme light`, `--path hooks/list-desktop-dark.png --viewport desktop --theme dark`, `--path hooks/list-phone-light.png --viewport phone --theme light`, click `--role switch --name "Enable hook no-rm"`, confirm git commit (`git --run-id hooks-check knowledge -- log -1 --stat`), then visit `/hooks/new`, open `#hook-import > summary`, fill `--label "JSON or shell command"`, click **Parse & fill form**, and confirm zero console errors.

## Journeys
`e2e/journeys/catalog/hooks.spec.mjs`:
- hooks in Mixtape show their manifest; none outside
- Hooks and Memory sections fold on their own and stay folded (sessionStorage)
- a hand-made agent hook shows outside Mixtape
- signed out, a Mixtape hook has no Delete hook
- New hook (Preview, a key refused, Create) and Edit hook keeping the script's file name (stale edits, project scope 404 and signed-out/CSRF refusals are HTTP-tested in `crates/mixtape-web/tests/suite/hooks_subagents.rs`)
- Delete hook in its drawer removes it from Mixtape in one commit (synced automatically under Live background sync, decision 0108)

`e2e/journeys/catalog/hooks-outside-import.spec.mjs`:
- T-108a remote `~/.local/bin` owner hook recognition, calm `.badge-muted` tool-owned pills (zero red `.row-flag`), signed-out **Sign in to import**, **Review proposal**, passkey-confirmed `POST /import/remote-hook` with **Only on `<machine>`** checked/unchecked, remote **Leave it outside**, and local tool-owned `allow_tool=1` import

`e2e/journeys/catalog/hook-scripts.spec.mjs`:
- a hook brought in before is skipped by mxtp where its script is missing ("hook legacy skipped here: … is not on this machine"), and repaired from Home with **Import** (its script); background sync sends the repair with no tap and the paired machine then runs it
- bringing in a hook that calls a script carries it, background sync sends it with no tap (decision 0108), and a paired machine without the script runs the hook (`[data-carries]` / `[data-outside]` on manual Check before sending are unit-tested in `crates/mixtape-web/src/distribute/tests/send.rs`)

`e2e/journeys/day-in-the-life/hooks-and-machines-day.spec.mjs` (two paired machines with
Claude Code, Codex and Gemini CLI):
- New hook refuses a script holding a key in place (nothing committed or written), then a
  clean hook is created and synced via background sync with no tap, and mxtp writes it into Claude Code, Codex and
  Gemini CLI with its matcher and timeout
- Edit hook changes its tools (`Bash|Edit`) and script; the next update rewrites every
  agent's entry on both machines
- a hook wrapping `~/.claude/hooks/guard.py`, which only workstation has: installed there,
  skipped on laptop (a line in `mxtp run`, never a red line on Machines: decision
  0089); once the script is deleted from workstation
  the next run takes the managed entry out of every agent's settings there
- (`multi-machine-day.spec.mjs` also confirms a new hook with its script syncs under Live background sync with zero passkey taps)

## Evidence
Screenshots of both sections and the open drawers; the title counts
(`"1 in Mixtape · 1 outside"`, or `"1 in Mixtape · N pending · 1 outside"` when proposals wait). Delete hook: one Knowledge commit "Delete hook no-rm in Mixtape"
removing `hooks/no-rm/hook.toml` and `check.sh`, the folder gone, Knowledge's remote at
that commit (sent), the flash "Removed from Mixtape…" and `"1 in Mixtape"` in `hooks.spec.mjs` when `no-force-push` remains (`"0 in Mixtape"` when deleting the sole seeded `no-rm`).

## Gaps
- **This machine only** from Home, the refused shapes (a missing file, a folder, a link,
  outside the home, unclear commands, other paths, a secret in the script, key files, files
  beside it) and limits holding no paired machine are driven in
  `crates/mixtape-web/tests/suite/hook_scripts.rs`, not in a browser journey.
- Browser E2E does not yet drive inline pause/enable (`POST /hooks/{scope}/{name}/enabled`) or Edit-form **Enabled on machines**, `/hooks/new/import` (**Parse & fill form** / **Load into form**), or `#hook-proposals` **Approve & Enable** / **Approve Paused** (all HTTP-tested in `crates/mixtape-web/tests/suite/hooks_subagents.rs`).
- Project hooks (`.agents/hooks`) and the "Script missing" flag aren't driven (no seeded
  broken hook). **Import** and **Import all** are driven in
  `import.md`.
- What mxtp installs from a hook is the client area's journey.

## Gotchas
- A Mixtape hook's drawer holds the Delete hook `<summary>`: open the row with
  `:scope > summary`, not the first summary inside.
- The outside-hook journey writes `~/.claude/settings.json` in the hub's sandbox home and
  removes it; wait 3 s for the hub's cache either side.
- Known UI link nuance: the signed-out `"Sign in to review"` link under `#hook-proposals` currently emits an unencoded `#` (`/signin?next=/hooks#hook-proposals`), so browsers drop the fragment from `next` (unlike `#outside`'s `%23outside`).
