# Memory

## Routes
- `GET /memory`
- `POST /memory/dream`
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
- `POST /import/stray-note`
- `GET /proposals`
- `POST /proposals/{id}/approve`
- `POST /proposals/{id}/decline`
- `POST /send/start`
- `POST /send/finish`

## Sub-features
- **Dreaming** (`#dreaming`): background memory consolidation policy (`mixtape/dream.toml`)
  controlled from `/memory#dreaming`. Off by default; enabling or changing schedule,
  machine, or allowlisted agent (`DreamAgent`) requires passkey session verification
  (24-hour window or confirmation grant), while turning it off is 1-click without
  re-verification. Paired machines run via `mxtp dream status|run|maybe` (cross-harness
  `symlink_metadata` session counter including Claude subagent sessions, strict allowlisted
  argv runner — including Antigravity `agy` `--settings=` least-privilege allowlist and
  fail-closed detection of empty exit-0 / soft-denial runs — `dream.lock`, and 60-minute
  backoff), report finished runs via `POST /api/dream/report` (client bearer token matching
  the reported machine; secrets masked before saving to 0600 `dream-runs.json`, capped at
  10), and query fleet status via `GET /api/dream/status` (client token or passkey session).
- Content scanner (decision "Content scanner flags risky text without blocking"): a flagged note shows the red `!` and
  a few words on its row, and its page has the flag at the top of the margin with its lines
  behind an expand, plus owner-only SHA-256-pinned **Dismiss** / **Restore** controls
  (`POST /flags/dismiss`, `POST /flags/restore` in `security.md`). Clean notes show nothing.
- List with live filters (`data-live`, a plain GET without script): text (name, description), Host (All Hosts / Shared / each host
  named in `metadata.host`), Kind tabs (all, user, feedback, project, reference, untyped);
  host-scoped notes show their host; "No note matches."; collapsible **In Mixtape**
  (initial 15-row window with **Show more** pagination) and **Outside Mixtape** sections.
- Select mode on the global Memory list (`/memory?select=1`, **Select** in the toolbar,
  **Done** to leave): checkboxes, **Select all** (then **Clear**), a live "N selected",
  and **Delete**, which posts `/memory/bulk` and lands on `/memory/confirm` listing the
  exact notes ("Delete 2 notes?", name and file each). Its **Delete 2 notes** posts with
  `confirmed=1`: one Knowledge commit "Delete 2 memory notes in Mixtape", sent; **Cancel**
  deletes nothing. A note git ignores is refused (its deletion couldn't be undone).
- A project scope lists Claude Code's per-repo notes ("No memory for this project yet."),
  without a host picker.
- Note page: description, kind, host, file, "Links to" (with "(no page yet)" for missing
  targets) and "Linked from"; `[[name]]` in the text becomes a link only when that note
  exists; **Duplicate note** (`POST /memory/{name}/duplicate`), **Copy raw markdown**, and
  inline **Delete note** confirmation for store notes (signed in only): one Knowledge
  commit "Delete memory <name> in Mixtape", sent; the page is then 404.
- Edit and Save store notes (including `memory/hosts/<host>/…`): one Knowledge commit
  `Edit memory <name> in Mixtape`, sent.

- **From your machines** (`#from-machines`, decision "Hub proposals storage and
  cross-machine memory return"): notes paired machines sent and the owner hasn't decided on, one expandable row
  each (file, description, machine; "In Mixtape" or "Replaces Mixtape's" when the store has
  that file): the rendered, sanitised preview, the scanner's flags, From, Project, Found
  (`~/...` on that machine) and Goes to (`memory/projects/<project>/<file>`). Signed in:
  **Import** (or **Use this copy**) commits it to Knowledge ("Bring Claude Code's note
  staging.md on shop in from laptop") and sends it like any save (a tap, or background sync
  when Live and clean); **Decline** commits nothing. Either way the hub drops the note's
  text and the row goes; the machine reads the outcome from `GET /api/proposals`. Signed
  out: no buttons, "Sign in to bring them in"; a read-only hub has none. A project page
  lists only that project's notes.
- **Universal outside memory & stray Global import** (`#outside`, `POST /import/stray-note`,
  `POST /import/notes`, `GET /api/admin/memory/outside`, `POST /api/admin/memory/import`):
  hub-local registered project notes, hub-local unregistered (`stray_memory`) Claude Code
  notes (importable directly into Global `memory/<slug>.md`), and paired remote machines'
  outside notes (`Report::memory_outside`, zero-secret bounded metadata) all surface with
  calm machine pills, 1-click **Import**, **Import all** (local project + stray + clean
  staged non-replacing remote note proposals in one commit), machine-qualified
  **Leave it outside** (`memory:<machine>:<shown>`), collapsible CLI disclosure, and
  **Sign in to import** when signed out. CLI supports `mxtp memory outside [--machine M]`,
  `mxtp memory import [name|key|--all] [--machine M] [--dry-run] [--json]`, and
  `mxtp memory propose [name|key|--all] [--dry-run] [--json]`. Built-in MCP `bring_in`
  supports clean `stray-note:<folder>/<file>` items and refuses flagged or replacing proposals.
- `/proposals` lists every kind a machine or agent sent (notes, skills, subagents, hooks,
  instructions, edits). Hook proposals render full hook metadata, unified diff when editing an existing
  hook, full script + carried files, scanner flags, and passkey-guarded **Approve & Enable**,
  **Approve Paused**, and **Reject** actions (same partial as `/hooks#hook-proposals`). A skill
  whose name Mixtape has, a new-hook proposal colliding with an existing hook, a stale hook
  edit whose live hook changed meanwhile, or an edit made on an older Knowledge says why and
  offers only Decline / Reject. Hook proposals always require owner passkey confirmation
  (`approve_proposal:<id>`) and refuse `Actor::Agent` and `Actor::Cli`.

## How to get to it (user POV)
- Rail **Memory** → `#dreaming` controls, filters, **Show more** → a row → wiki links / aside links → **Duplicate note** / **Copy raw markdown** / pencil → **Save**.
- A note's page → **Delete note** → **Delete**. Memory → **Select** → tick notes → **Delete** → the confirm page → **Delete N notes**. A section's header folds it.
- Terminal: `mxtp memory list|show|add|edit|delete`, `mxtp dream status|run|maybe`.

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
- Import commits the note and sends it with a tap; Decline drops the other
- the next update carries the note to workstation, and laptop sends nothing again

Unit tests: `proposals.rs` and `proposal_review.rs` in `mixtape-web` (auth, body limit,
keys refused, per-login limit, one proposal per key, approve commits and drops the text,
decline drops it, signed out and read-only refused), `crates/mixtape-client/tests/suite/memory_return.rs`
(once per content, idle run writes and sends nothing, keys, `[keep]` and links stay), and
`crates/mixtape-client/src/dream.rs` / `crates/mixtape-web/src/dream.rs` (Dreaming policy,
Antigravity `--settings=` allowlist, fail-closed soft-denial, Claude subagent session counting).

`e2e/journeys/catalog/memory.spec.mjs`:
- the list filters by text, host and kind
- a project with no notes says so
- wiki links resolve, navigate and show backlinks
- a host's note shows its host and file
- saving a note commits it to Knowledge, and new links show
- saving a host's note commits it under that host's folder
- Duplicate note copies a memory note in one commit and Copy raw markdown is present
- Delete note on a note's page removes it in one commit
- Select, pick two, Delete: the confirm page lists exactly those, then one commit
- Cancel on the confirm page deletes nothing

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

- Notes from another machine whose mxtp predates the way back still show only as
  Home's "2 notes on laptop aren't in Mixtape yet" (to `/memory#outside`, which lists only
  the hub's own notes); updating mxtp there turns them into proposals.
- Non-note proposals (skills, subagents, hooks from Local Mixtape) are covered by unit
  tests only; no journey drives `/proposals` with them yet.

## Gotchas
- `memory/index.md` has no frontmatter and isn't listed as a note.
- The Kind tabs are radio inputs inside labels: click `label.tab`.
- Select's checkboxes sit outside the bulk form (`form="bulk"`); find them by their
  labels ("Choose scratch-b"). The confirm page's button names the count ("Delete 2 notes").
- A folded section stays folded for the browser tab (sessionStorage `mixtape.fold.<id>`),
  and the owner's page is shared by every journey on a worker: clear it after folding.
