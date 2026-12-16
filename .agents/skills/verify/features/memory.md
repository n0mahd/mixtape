# Memory

## Routes
- `GET /memory`
- `POST /memory/dream`
- `POST /settings/dream`
- `GET /api/admin/dream`
- `PATCH /api/admin/dream`
- `GET /memory/confirm`
- `POST /memory/bulk`
- `GET /memory/{name}`
- `POST /memory/{name}/duplicate`
- `POST /memory/{name}/delete`
- `GET /memory/{name}/edit`
- `POST /memory/{name}/edit`
- `POST /api/dream/report`
- `GET /api/dream/status`
- `GET /api/admin/memory/outside`
- `POST /api/admin/memory/import`
- `POST /import/note`
- `POST /import/notes`
- `POST /import/stray-note`
- `POST /import/keep`
- `GET /api/proposals`
- `POST /api/proposals`
- `GET /api/admin/memory`
- `GET /api/admin/memory/{*name}`
- `PUT /api/admin/memory/{*name}`
- `DELETE /api/admin/memory/{*name}`
- `GET /api/admin/proposals`
- `POST /api/admin/proposals/{id}/approve`
- `POST /api/admin/proposals/{id}/decline`
- `GET /proposals`
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`
- `POST /send/start`
- `POST /send/finish`

## Sub-features
- **Dreaming** (`#dreaming`): background consolidation and instruction-pruning policy
  (`mixtape/dream.toml`) with independent 3-way scopes (`Off` / `Suggest` / `On`) for
  **Memory** (default `On`), **Instructions** (default `Suggest`), and **Skills** (default
  `Suggest`). Primary controls live under **Settings → Dreaming** (`/settings#dreaming`,
  `POST /settings/dream`, loading hub harness facts via `s.machine_facts()`, never
  `s.snapshot()`); `/memory#dreaming` shows a compact status summary bar linking to
  `/settings#dreaming` while keeping `POST /memory/dream` compatible. Off by default;
  enabling or changing scopes, schedule, machine, or allowlisted agent (`DreamAgent`: `claude-code`, `codex`, `opencode`, `antigravity`, `gemini`, `pi`)
  requires passkey session verification (using the owner's configurable verification window
  — `Always ask`, `1 hour`, `8 hours`, `24 hours` default, or `7 days` — or a confirmation
  grant), while turning it off is 1-click without re-verification. CLI & Admin API parity via
  `GET`/`PATCH /api/admin/dream` and `mxtp dream status [--json]|configure|run|maybe`.
  Paired machines intersect local signed `mixtape/dream.toml` scopes with Hub status via
  `intersect_stricter` (`Off < Suggest < On`, so Hub downgrades take effect immediately while
  unsigned Hub responses cannot escalate), enforce scopes via Antigravity dynamic
  `permissions.allow` + explicit session `permissions.deny` across all 16 Mixtape write tools
  and Claude Code `--disallowedTools` (skipping cleanly when all 3 scopes are `Off`), enforce
  `dream.lock` and 60-minute failure backoff, report finished runs via `POST /api/dream/report`
  (client bearer token matching the reported machine; secrets masked before saving to 0600
  `dream-runs.json`, capped at 10), and query fleet status via `GET /api/dream/status`.
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged note shows the red `!` and
  a few words on its row, and its page has the flag at the top of the margin with its lines
  behind an expand, plus owner-only SHA-256-pinned **Dismiss alert** / **Restore alert** controls
  (`POST /flags/dismiss`, `POST /flags/restore` in `security.md`). Clean notes show nothing.
- List with live filters (`data-live`, a plain GET without script): text (name, description), Host (All Hosts / Shared / each host
  named in `metadata.host`), Kind tabs (`All`, `user`, `feedback`, `project`, `reference`, `untyped`);
  host-scoped notes show their host; "No note matches."; collapsible **In Mixtape**
  (initial 15-row window with `Show more (<N> remaining)` pagination) and **Outside Mixtape** sections (local/stray groups also use `Show more (<N> remaining)`).
- Select mode on the global Memory list (`/memory?select=1`, **Select** in the toolbar,
  **Done** to leave): checkboxes, **Select all** (then **Clear**), a live "N selected",
  and **Delete**, which posts `/memory/bulk` and lands on `/memory/confirm` listing the
  exact notes ("Delete 2 notes?", name and file each). Its **Delete 2 notes** posts with
  `confirmed=1`: one Knowledge commit "Delete 2 memory notes in Mixtape", sent; **Cancel**
  deletes nothing. A note git ignores is refused (its deletion couldn't be undone).
- A project scope lists imported project store notes (`memory/projects/<project>/…`) and Claude Code's per-repo notes (`"No memory for this project yet."`; `"No memory for this scope yet."` on empty Global), switching the heading to `<agent>'s notes` when all listed notes are local and hiding the host picker, `#dreaming`, and **Select** mode.
- Note page: description, kind, host, file, "Links to" (with "(no page yet)" for missing
  targets) and "Linked from"; `[[name]]` in the text becomes a link only when that note
  exists; **Duplicate note** (`POST /memory/{name}/duplicate`), **Copy raw markdown**,
  inline **Import** (`POST /import/note` with `to=detail`, or **Sign in** when signed out)
  for local outside project notes, and inline **Delete note** confirmation for store notes
  (signed in only): one Knowledge commit "Delete memory <name> in Mixtape", sent; the page
  is then 404.
- Edit and Save store notes (including `memory/hosts/<host>/…` and imported project store
  notes `memory/projects/<project>/…` via `/memory/{name}/edit?scope=<project>`): one
  Knowledge commit `Edit memory <name> in Mixtape`, sent.

- **From your machines** (`#from-machines`, decision "Hub proposals storage and
  cross-machine memory return"): notes paired machines sent and the owner hasn't decided on, one expandable row
  each (file, description, machine, `proposal-scope` disambiguation badge for stray/project
  notes; "In Mixtape" or "Replaces Mixtape's" when the store has that file): the rendered,
  sanitised preview, the scanner's flags, From, Project / Scope, Found (`~/...` on that
  machine) and Goes to (`memory/projects/<project>/<file>` or `memory/<slug>.md` for T-108d
  stray-to-Global notes). Signed in: **Import** (or **Use this copy**) commits it to Knowledge
  and sends it via background sync when Live (no tap); **Decline** commits nothing. Either
  way the hub drops the note's text and the row goes; the machine reads the outcome from
  `GET /api/proposals`. Signed out: no buttons, `"Sign in to import"`; a read-only hub has
  none. A project page lists only that project's notes.
- **Universal outside memory & stray Global import** (`#outside`, `POST /import/stray-note`,
  `POST /import/notes`, `GET /api/admin/memory/outside`, `POST /api/admin/memory/import`):
  hub-local registered project notes, hub-local unregistered (`stray_memory`) Claude Code
  notes (importable directly into Global `memory/<slug>.md`), and paired remote machines'
  outside notes (`Report::memory_outside`, zero-secret bounded metadata) all surface with
  calm machine pills, remote row actions (1-click **Import** for staged `new`, **Review proposal** `#from-machines` for `differs`, `Pending` + `Stage now from CLI` `mxtp memory propose --all` for `pending`), **Import all** (local project + stray + clean
  staged non-replacing remote note proposals in one commit), machine-qualified
  **Leave it outside** (`memory:<machine_lower>:<shown>`), and
  **Sign in to import** when signed out. CLI supports `mxtp memory outside [--machine M] [--json]`,
  `mxtp memory import [name|key|--all] [--machine M] [--dry-run] [--json]`, and
  `mxtp memory propose [name|key|--all] [--dry-run] [--json]`. Built-in MCP exposes `list_memory`, `read_memory`, `upsert_memory`, `list_proposals`, `list_review_items`, and `bring_in` (supports clean `note:`, `stray-note:<folder>/<file>`, and `proposal:` items; refuses flagged or replacing proposals).
- `/proposals` lists every kind a machine or agent sent (notes, skills, subagents, hooks,
  instructions, edits). Agent-staged `Kind::Edit` proposals come from MCP `propose_edit`
  (`target: "memory"|"instruction"|"skill"`, with per-file SHA-256 `edit_base` conflict
  detection and `summary`) and `upsert_skill(..., automated: true)` Decision 0109 fallback
  (clean `.md`-only private/project skills auto-apply; secrets and auto-starting files
  hard-refuse; non-Markdown/script files, scanner warnings, or `public` scope stage on
  `/proposals`). Each `Kind::Edit` row is a collapsible `<details>` disclosure showing
  `Edit`/`New` (or `In Mixtape` when unchanged) plus `Suggested edit` on agent-staged non-identical proposals (or `edit` on machine-sent edits), per-file unified diff hunks (`+N`/`-N` and
  `New file ·`), and **Approve** / **Dismiss** buttons (accessible names
  `"Approve <label> from <source>"` / `"Dismiss <label> from <source>"`). Hook proposals
  render full hook metadata, unified diff when editing an existing hook, full script +
  carried files, scanner flags, and passkey-guarded **Approve & Enable**, **Approve Paused**,
  and **Reject** actions (same partial as `/hooks#hook-proposals`). A skill whose name Mixtape
  has, a new-hook proposal colliding with an existing hook, a stale hook edit whose live hook
  changed meanwhile, or an edit whose per-file `edit_base` (or legacy git `base`) changed says
  why and offers only Decline / Dismiss / Reject. `Kind::Hook`, `Kind::Skill`, and
  script/executable/auto-start/hook-path `Kind::Edit` proposals all require owner passkey
  confirmation (`approve_proposal:<id>`) in the browser; `Kind::Hook` refuses `Actor::Agent`
  and `Actor::Cli`, and **any** agent-staged proposal (`stored.is_agent()`) unconditionally
  refuses `Actor::Agent` self-approval (`list_review_items` emits `fix: "owner"`, `id: null`;
  `Actor::Agent` is also refused for subagent, edit, replacing, flagged, secret-bearing, and
  scripted-skill proposals).

## How to get to it (user POV)
- Rail **Memory** → `#dreaming` compact status summary bar (links to **Settings → Dreaming** `/settings#dreaming` for controls), filters, **Show more** → a row → wiki links / aside links → **Duplicate note** / **Copy raw markdown** / pencil → **Save**.
- A note's page → **Delete note** → **Delete**. Memory → **Select** → tick notes → **Delete** → the confirm page → **Delete N notes**. A section's header folds it.
- Terminal: `mxtp memory list|show|set|outside|import|propose|remove`, `mxtp proposals list|approve|decline`, `mxtp dream status|configure|run|maybe`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`.agents/skills/verify/bin/control-mixtape launch --run-id mem-check`) and `.agents/skills/verify/bin/control-mixtape doctor --run-id mem-check` passed.

- **Inspect Memory list and `#dreaming` off by default.** Run `.agents/skills/verify/bin/control-mixtape browser --run-id mem-check goto /memory`, `.agents/skills/verify/bin/control-mixtape browser --run-id mem-check snapshot --aria --path memory/list.aria.txt`, and `.agents/skills/verify/bin/control-mixtape browser --run-id mem-check screenshot --path memory/list-desktop.png --viewport desktop --theme light` + `--path memory/list-phone.png --viewport phone --theme dark` (`horizontalOverflow: false`, `errors: []`). Confirm `#dreaming` shows off by default.
- **Verify CLI dreaming status.** Pair a machine first (`.agents/skills/verify/bin/control-mixtape pair --run-id mem-check laptop`), then run `.agents/skills/verify/bin/control-mixtape mxtp --run-id mem-check laptop -- dream status --json`.

## Journeys
`e2e/journeys/day-in-the-life/memory-return.spec.mjs`:
- laptop's mxtp sends its notes once; a note with a key stays there
- the hub refuses a note holding a key, even sent by hand
- Home's To review leads to Memory, where each note shows with a preview
- Bring in commits the note and syncs it with no tap; Decline drops the other
- the next update carries the note to workstation, and laptop sends nothing again

`e2e/journeys/catalog/instructions-memory-outside-import.spec.mjs`:
- T-108d stray Global memory import (`POST /import/stray-note`), remote outside memory (`On other machines` + zero-secret `Report::memory_outside`), signed-out **Sign in to import**, machine-qualified **Leave it outside**, and atomic **Import all** (`POST /import/notes`)

Unit tests: `proposals.rs` and `proposal_review.rs` in `mixtape-web` (auth, body limit,
keys refused, per-login limit, one proposal per key, approve commits and drops the text,
decline drops it, signed out and read-only refused, agent self-approval guard, `edit_has_scripts`),
`crates/mixtape-web/tests/suite/core_mcp.rs` (`propose_edit`, `upsert_skill(automated: true)` fallback),
`crates/mixtape-core/src/dream.rs` (`check_skill_auto_apply`, `intersect_stricter`),
`crates/mixtape-client/tests/suite/memory_return.rs`, `crates/mixtape-client/tests/suite/memory.rs`
(once per content, idle run writes and sends nothing, per-repo links, keys, `[keep]` and links stay), and
`crates/mixtape-client/src/dream.rs` / `crates/mixtape-web/src/dream.rs` (plus integration suites `crates/mixtape-client/tests/suite/dream.rs`, `crates/mixtape-web/tests/suite/dream.rs`, `crates/mixtape-web/tests/suite/memory_delete.rs`, and `crates/mixtape-web/tests/suite/flag_acks.rs` covering Dreaming policy,
Antigravity `--settings=` allow+deny, Claude `--disallowedTools`, fail-closed soft-denial, Claude subagent session counting, memory delete, and flag dismissals).

`e2e/journeys/catalog/dream.spec.mjs`:
- `/memory#dreaming` compact summary bar links to `/settings#dreaming`
- Settings → Dreaming 3-way scopes (`Off` / `Suggest` / `On`) for Memory, Instructions, and Skills autosave, persist across reload, commit `mixtape/dream.toml`, reflect on `/memory`, warn when all 3 scopes are Off, and turn Off in 1 click

`e2e/journeys/catalog/memory.spec.mjs`:
- the list filters by text, host and kind
- a project with no notes says so
- wiki links resolve, navigate and show backlinks
- a host's note shows its host and file
- saving a note commits it to Knowledge, and new links show
- saving a host's note commits it under that host's folder
- Duplicate note copies a memory note in one commit and Copy raw markdown is present
- Delete note, bulk Select + confirm page, and Cancel on confirm (single consolidated test)

`e2e/journeys/catalog/hooks.spec.mjs`:
- Hooks and Memory sections fold on their own, stay folded, and filtering opens Memory

## Evidence
Screenshots; git commit subject and path (`memory/verify-outcomes.md`,
`memory/hosts/laptop/disk.md`), text at HEAD. Deletes: the commit's subject and exactly the
deleted files, the files gone from disk and the other notes (and `memory/hosts/…`) kept,
Knowledge's remote at that commit (sent), and no commit before the confirm page's Delete.
Visual baselines for Memory with Select on and the confirm page.

## Gaps
- Per-repo agent notes (`~/.claude/projects/<repo>/memory`) are read-only and not seeded,
  so a project's notes list and its "<agent>'s notes" heading aren't driven.
- **Import** / **Import all** for Claude Code's per-repo notes are driven in
  `import.md`; bringing one in while sync is Live sends it with no tap in
  `day-in-the-life/multi-machine-day.spec.mjs`.

- Notes from another machine whose legacy `mxtp` predates `Report::memory_outside` and proposals still show only as Home's "2 notes on laptop aren't in Mixtape yet"; modern `mxtp` populates `/memory#outside` (`On other machines`) and `#from-machines`.
- Skill, hook, subagent, and instruction proposals are driven on their own section pages (`skills-outside-import`, `hooks-outside-import`, `subagents-outside-import`, `instructions-memory-outside-import`), while the unified `/proposals` page and `Kind::Edit` proposals are covered by unit tests only.

## Gotchas
- `memory/index.md` has no frontmatter and isn't listed as a note.
- The Kind tabs are radio inputs inside labels: click `label.tab`.
- Select's checkboxes sit outside the bulk form (`form="bulk"`); find them by their
  labels ("Choose scratch-b"). The confirm page's button names the count ("Delete 2 notes").
- A folded section stays folded for the browser tab (sessionStorage `mixtape.fold.<id>`),
  and the owner's page is shared by every journey on a worker: clear it after folding.
- On `/settings#dreaming`, scope radio buttons sit inside `label.dream-seg-opt` and autosave via `application/x-www-form-urlencoded` POST (`Accept: application/json`); on `/proposals`, each proposal row is a collapsed `<details>` disclosure — click its summary before clicking the **Approve** / **Dismiss** buttons inside.
