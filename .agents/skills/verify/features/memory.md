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
- `GET /api/outbox`
- `POST /api/outbox`
- `GET /api/admin/memory`
- `GET /api/admin/memory/{name...}`
- `PUT /api/admin/memory/{name...}`
- `DELETE /api/admin/memory/{name...}`
- `GET /api/admin/proposals`
- `POST /api/admin/proposals/{id}/approve`
- `POST /api/admin/proposals/{id}/decline`
- `GET /proposals`
- `GET /from-machines`
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`
- `GET /api/ui/screen`
- `POST /api/ui/action`
- `POST /send/start`
- `POST /send/finish`

## Sub-features
- **Dreaming** (`#dreaming`): background consolidation and instruction-pruning policy
  (`mixtape/dream.toml`) with independent 3-way scopes (`Off` / `Suggest` / `On`) for
  **Memory** (default `On`), **Instructions** (default `Suggest`), and **Skills** (default
  `Suggest`). Primary controls live under **Settings → Dreaming** (`/settings#dreaming`,
  `POST /settings/dream`, loading hub harness facts via `s.state.MachineFacts()`; Desktop puts
  Dreaming controls first with `Past Dreams` collapsed by default); `/memory#dreaming` shows a compact status summary bar linking to
  `/settings#dreaming` while keeping `POST /memory/dream` compatible. Off by default;
  enabling or changing scopes, schedule, machine, or allowlisted agent (`dream.Agent` in `internal/core/dream/dream.go`)
  requires passkey session verification (24-hour window or confirmation grant), while
  turning it off is 1-click without re-verification. CLI & Admin API parity via
  `GET`/`PATCH /api/admin/dream` and `mxtp dream status [--json]|configure|run|maybe`.
  Paired machines compute Antigravity's `--settings=` MCP tool allowlist dynamically from
  active scopes (skipping cleanly when all 3 scopes are `Off`), enforce `dream.lock` and
  60-minute failure backoff, report finished runs via `POST /api/dream/report` (client
  bearer token; handler unconditionally binds `report.Machine = client.Machine`; secrets masked before saving to 0600
  `dream-runs.json`, capped at 10), and query fleet status via `GET /api/dream/status`.
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged note shows the red `!` and
  a few words on its row, and its page has the flag at the top of the margin with its lines
  behind an expand, plus owner-only SHA-256-pinned **Dismiss** / **Restore** controls
  (`POST /flags/dismiss`, `POST /flags/restore` in `security.md`). Clean notes show nothing.
- List with live filters (`data-live`, a plain GET without script): text (name, description), Host (`All hosts` / `Shared` / each host
  named in `metadata.host`), Kind tabs (all, user, feedback, project, reference, untyped);
  host-scoped notes show their host; "No note matches."; collapsible **In Mixtape**
  (initial 15-row window with **Show more** pagination) and **Outside Mixtape** sections.
- Select mode on the global Memory list (`/memory?select=1`, **Select** in the toolbar,
  **Done** to leave): checkboxes, **Select all** (then **Clear**), a live "N selected",
  and **Delete**, which posts `/memory/bulk` and lands on `/memory/confirm` listing the
  exact notes ("Delete 2 notes?", name and file each). Its **Delete 2 notes** posts with
  `confirmed=1`: one Knowledge commit "Delete 2 memory notes in Mixtape", sent; **Cancel**
  deletes nothing.
- A project scope lists Claude Code's per-repo notes ("No memory for this project yet."),
  without a host picker. Read-only `scope=agent:<slug>` renders backed-up persistent agent workspace notes (strictly write-refused across Web/API/ops).
- Note page: description, kind, host, file, "Links to" (with "(no page yet)" for missing
  targets) and "Linked from"; `[[name]]` in the text becomes a link only when that note
  exists; **Duplicate note** (`POST /memory/{name}/duplicate`), **Copy raw markdown**,
  inline **Import** (`POST /import/note`, or **Sign in** when signed out)
  for local outside project notes, and inline **Delete note** confirmation for store notes
  (signed in only): one Knowledge commit "Delete memory <name> in Mixtape", sent; the page
  is then 404.
- Edit and Save store notes (including `memory/hosts/<host>/…` and imported project store
  notes `memory/projects/<project>/…` via `/memory/{name}/edit?scope=<project>`): one
  Knowledge commit `Edit memory <name> in Mixtape`, sent.

- **From your machines & auto-supersede** (`#from-machines`, decision "Hub proposals storage and
  cross-machine memory return"): notes paired machines sent and the owner hasn't decided on, one expandable row
  each (file, description, machine, `proposal-scope` disambiguation badge for stray/project
  notes; "In Mixtape" or "Replaces Mixtape's" when the store has that file): the rendered,
  sanitised preview, the scanner's flags, From, Project / Scope, Found (`~/...` on that
  machine) and Goes to (`memory/projects/<project>/<file>` or `memory/<slug>.md` for
  stray-to-Global notes). `hubapi.ProposalTargetKey` + `supersedeMatchingWaiting` automatically
  decline older waiting proposals from the same `(isAgent, clientID, machine, kind, scope, targetPath)`
  on `Submit`, `SubmitAgent`, and `MarkDecided` (dropping superseded file payloads), and
  `ui.DedupePendingProposals` collapses duplicate pending rows newest-first across Web & Desktop. Signed in: **Import** (or **Use this copy**) commits it to Knowledge
  and sends it via background sync when Live (no tap); **Decline** commits nothing. Either
  way the hub drops the note's text and the row goes; the machine reads the outcome from
  `GET /api/proposals`. Signed out: no buttons, `"Sign in to import"`; a read-only hub has
  none. A project page lists only that project's notes.
- **Universal outside memory & stray Global import** (`#outside`, `POST /import/stray-note`,
  `POST /import/notes`, `GET /api/admin/memory/outside`, `POST /api/admin/memory/import`):
  hub-local registered project notes, hub-local unregistered (`store.StrayNotes` / JSON `stray_notes`) Claude Code
  notes (importable directly into Global `memory/<slug>.md`), and paired remote machines'
  outside notes (`catalog.Report.MemoryOutside`, zero-secret bounded metadata) all surface with
  calm machine pills, 1-click **Import**, **Import all** (local project + stray + clean
  staged non-replacing remote note proposals in one commit), machine-qualified
  **Leave it outside** (`memory:<machine_lower>:<shown>`), collapsible CLI disclosure, and
  **Sign in to import** when signed out. Note: `GET /api/admin/memory/outside` returns hub-local `project_notes` and `stray_notes` only (ignoring `?machine=`); CLI supports `mxtp memory outside`,
  `mxtp memory import [name|key|--all] [--machine M] [--dry-run] [--json]`, and
  `mxtp memory propose [name|key|--all] [--dry-run] [--json]`. Built-in MCP `bring_in`
  supports clean `stray-note:<folder>/<file>` items and refuses flagged or replacing proposals.
- `/proposals` (aliased at `/from-machines`) lists every kind a machine or agent sent (notes, skills, hooks,
  instructions, edits). Hook proposals render full hook metadata, Myers context diff when editing an existing
  hook, full script + carried files, scanner flags, and top-of-drawer passkey-guarded **Approve & Enable**,
  **Approve Paused**, and **Reject** actions (same partial as `/hooks#hook-proposals`). A skill
  whose name Mixtape has, a new-hook proposal colliding with an existing hook, a stale hook
  edit whose live hook changed meanwhile, or an edit made on an older Knowledge says why and
  offers only Decline / Reject. `catalog.ProposalHook`, `catalog.ProposalSkill`, and script-bearing
  `catalog.ProposalEdit` proposals require owner passkey confirmation (`approve_proposal:<id>`)
  in the browser; `ApproveProposalWithMode` strictly refuses `actor.IsAgent()`.

## How to get to it (user POV)
- Rail **Memory** → `#dreaming` summary bar (links to `/settings#dreaming`), filters, **Show more** → a row → wiki links / aside links → **Duplicate note** / **Copy raw markdown** / pencil → **Save**.
- A note's page → **Delete note** → **Delete**. Memory → **Select** → tick notes → **Delete** → the confirm page → **Delete N notes**. A section's header folds it.
- Terminal: `mxtp memory list|show|set|outside|import|propose|remove`, `mxtp proposals list|approve|decline`, `mxtp dream status|configure|run|maybe`.

## Driving it with control-mixtape

Preconditions:

- Isolated world launched (`control-mixtape launch --run-id mem-check`) and `control-mixtape doctor --run-id mem-check` passed.

- **Inspect Memory list and `#dreaming` off by default.** Run `control-mixtape browser --run-id mem-check goto /memory`, `control-mixtape browser --run-id mem-check snapshot --aria --path memory/list.aria.txt`, and `control-mixtape browser --run-id mem-check screenshot --path memory/list-desktop.png --viewport desktop` + `--path memory/list-phone.png --viewport phone` (`horizontalOverflow: false`, `errors: []`). Confirm `#dreaming` shows off by default.
- **Verify CLI dreaming status.** On a paired machine run `control-mixtape mxtp --run-id mem-check laptop -- dream status`.

## Journeys
`e2e/journeys/day-in-the-life/memory-return.spec.mjs`:
- laptop's mxtp sends its notes once; a note with a key stays there
- the hub refuses a note holding a key, even sent by hand
- Home's To review leads to Memory, where each note shows with a preview
- **Import** (or **Use this copy**) commits the note and syncs it with no tap; **Decline** drops the other
- the next update carries the note to workstation, and laptop sends nothing again

`e2e/journeys/catalog/instructions-memory-outside-import.spec.mjs`:
- T-108d stray Global memory import (`POST /import/stray-note`), remote outside memory (`On other machines` + zero-secret `catalog.Report.MemoryOutside`), signed-out **Sign in to import**, machine-qualified **Leave it outside**, and atomic **Import all** (`POST /import/notes`)

Unit tests: `internal/hubapi/proposals_test.go`, `internal/web/instructions_memory_handlers_test.go`, `internal/ui/ui_test.go` (auth, body limit,
keys refused, per-login limit, auto-supersede via `ProposalTargetKey`, approve commits and drops the text,
decline drops it, signed out and read-only refused), `internal/client/e2e_sync_test.go`
(once per content, idle run writes and sends nothing, keys, `[keep]` and links stay), and
`internal/client/dream_test.go` / `internal/hubapi/dream.go` (Dreaming policy,
Antigravity `--settings=` allowlist, fail-closed soft-denial, Claude child-agent session counting).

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
- Memory: In Mixtape folds, and filtering opens it again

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

- Notes from another machine whose legacy `mxtp` predates `catalog.Report.MemoryOutside` and proposals still show only as Home's "2 notes on laptop aren't in Mixtape yet"; modern `mxtp` populates `/memory#outside` (`On other machines`) and `#from-machines`.
- Skill, hook, and instruction proposals are driven on their own section pages (`skills-outside-import`, `hooks-outside-import`, `instructions-memory-outside-import`), while the unified `/proposals` page and `catalog.ProposalEdit` proposals are covered by unit tests only.

## Gotchas
- `memory/index.md` has no frontmatter and isn't listed as a note.
- The Kind tabs are radio inputs inside labels: click `label.tab`.
- Select's checkboxes sit outside the bulk form (`form="bulk"`); find them by their
  labels ("Choose scratch-b"). The confirm page's button names the count ("Delete 2 notes").
- A folded section stays folded for the browser tab (sessionStorage `mixtape.fold.<id>`),
  and the owner's page is shared by every journey on a worker: clear it after folding.
